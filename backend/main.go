// 灵动 API 后端入口（S0 工程骨架，无业务实现）。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/controller"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/pkg/siteurl"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/router"
	"lingdong-api/internal/service/agent"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/authcfg"
	"lingdong-api/internal/service/authevent"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/calllog"
	channelsvc "lingdong-api/internal/service/channel"
	"lingdong-api/internal/service/configsync"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/contractderive"
	"lingdong-api/internal/service/docdocs"
	"lingdong-api/internal/service/presets"
	"lingdong-api/internal/service/pricing"
	"lingdong-api/internal/service/releasecheck"
	specsvc "lingdong-api/internal/service/spec"
	"lingdong-api/internal/service/stats"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/verify"
	"lingdong-api/internal/upgrader"
	"lingdong-api/internal/worker"
)

// httpShutdownDefault 是收到 SIGTERM 后等待在途 HTTP 请求的默认上限。
//
// 30s 覆盖 chat / embedding 这类秒级请求；同步图像（应用侧最长等 780–900s）不可能靠
// 调大预算解决 —— 那会让每次发布都要等十几分钟。长请求靠发布流程解决：
// 先从 LB/Nginx 摘流、drain 等在途请求落地，再发信号。
// 被切断的长请求按"客户端断开"处理：全额释放、不结算（见 deploy README 的断连口径）。
const httpShutdownDefault = 30 * time.Second

// httpShutdownBudget 解析 LD_HTTP_SHUTDOWN_SEC（整数秒，1–120，默认 30）。
//
// 上限 120s：再长就会与 compose stop_grace_period 冲突；长请求应走 drain.sh。
func httpShutdownBudget() time.Duration {
	raw := os.Getenv("LD_HTTP_SHUTDOWN_SEC")
	if raw == "" {
		return httpShutdownDefault
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 120 {
		logger.L().Warn("LD_HTTP_SHUTDOWN_SEC 非法，使用默认值",
			zap.String("value", raw), zap.Duration("default", httpShutdownDefault))
		return httpShutdownDefault
	}
	return time.Duration(n) * time.Second
}

// httpReadTimeout 解析 LD_HTTP_READ_TIMEOUT（秒，0=不设）。
//
// 用环境变量而不是常量：不同部署的上传体积与链路差异很大（跨境慢链路传 20MB），
// 120s 是个能挡住慢速攻击、又不至于误杀正常上传的折中值，但运维必须能调。
func httpReadTimeout() time.Duration {
	raw := os.Getenv("LD_HTTP_READ_TIMEOUT")
	if raw == "" {
		return 120 * time.Second
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 120 * time.Second
	}
	return time.Duration(n) * time.Second
}

func main() {
	// 子命令分发必须排在 flag.Parse 之前：`updater --once` 的参数属于执行器，
	// 交给主命令的 flag 集合去解析只会得到 "flag provided but not defined"。
	//
	// 为什么执行器是同一个二进制的一个子命令而不是第二个程序：它必须与后端**同源**。
	// 拆开就会出现"执行器 v2.4 + 后端 v2.6"的组合，而更新协议本身在变
	// （两段式 prepare/apply、失败码、进度刻度）—— 版本错配的表现是"更新卡住"。
	//
	// 构建号在分发之前注入：后端拉起的执行器与 systemd 直接拉起的执行器都要上报
	// 自己的真实版本，界面的"更新程序过旧"才能说出旧在哪一版。
	if os.Getenv("LD_BUILD_VERSION") == "" {
		_ = os.Setenv("LD_BUILD_VERSION", controller.Version)
	}
	if len(os.Args) > 1 && os.Args[1] == "updater" {
		os.Exit(upgrader.Main(os.Args[2:]))
	}

	showVersion := flag.Bool("version", false, "打印版本号后退出")
	flag.Parse()
	if *showVersion {
		fmt.Printf("lingdong-api %s\n", controller.Version)
		return
	}

	env := conf.Load()
	// 敏感环境变量已进入 Env 结构，立刻从进程环境中移除：
	// 插件子进程与同 UID 的 /proc/<pid>/environ 都读不到宿主密钥（B0 的跨平台主措施）。
	conf.UnsetSensitiveEnv()
	logger.Init(env.LogLevel)
	defer logger.Sync()
	log := logger.L()

	// gin 的运行模式必须在 router.New() **之前**设定：debug 模式会在注册路由时
	// 把完整路由表打到 stderr（管理端路径一览），而生产日志是要长期留存/外发的。
	switch env.AppEnv {
	case "dev", "test":
		gin.SetMode(gin.DebugMode)
	default:
		gin.SetMode(gin.ReleaseMode)
	}

	// 密钥闸门必须排在**任何数据访问之前**：APP_ENV 未声明、APP_ENCRYPTION_KEY
	// 空/公开/过短、生产 CORS=* 或测试验证码，都应在这里拒绝启动。
	if warns, verr := conf.ValidateSecrets(env); verr != nil {
		log.Fatal("密钥配置不安全，拒绝启动", zap.Error(verr))
	} else {
		for _, w := range warns {
			log.Warn("密钥配置风险（仅开发环境允许）", zap.String("detail", w))
		}
	}

	// 节点模式（每台机器自己的属性，必须走环境变量）：非法值拒绝启动。
	// 拼错时若静默按 full 跑，运维会以为"已经关掉了前端"，实际门户还开着。
	if err := conf.ValidateNodeMode(env); err != nil {
		log.Fatal("节点模式配置非法，拒绝启动", zap.Error(err))
	}
	if env.IsAPIMode() {
		log.Info("节点模式：纯 API（不提供门户/管理台/文档站；未登记路径一律 404）",
			zap.Bool("cluster", env.ClusterMode))
	} else {
		log.Info("节点模式：完整（门户 + API）",
			zap.Bool("cluster", env.ClusterMode))
	}

	if !env.CallIOEnabled {
		// 不阻塞启动：这是容量/合规开关，不是可用性开关。但桌面端「调用日志」
		// 的云端请求/响应正文依赖它；不提示的话，用户只会看到「正文为空」。
		log.Warn("调用报文留存未开启：桌面端调用日志将看不到云端请求/响应正文（设置 LD_CALL_IO=1 开启）")
	}

	gdb, err := db.Init(env.DatabaseURL)
	if err != nil {
		log.Fatal("初始化数据库失败", zap.Error(err))
	}
	// 对话思考参数的服务端翻译：平台参数在网关剥离，按模型预设注入上游字段。
	relay.SetReasoningInjector(func(modelID string, body []byte, preserveClient bool) ([]byte, error) {
		return contractderive.InjectReasoningWithMode(modelID, body, preserveClient)
	})
	// 日界自检：门户「今日/本月」由 LD_TZ 决定，而依赖 CURRENT_DATE 的旧查询走
	// 数据库会话时区。两者偏移不一致时每天 00:00–08:00 的调用会归错日，且没有任何报错。
	stats.CheckSessionTimezone(context.Background())
	// LD_SCHEMA_MIGRATE=off：生产已预迁移时跳过阻塞 DDL，但仍执行数据迁移/种子/文档。
	// 校验失败必须拒绝启动，避免带着旧表结构对外服务。
	schemaMigrateOff := strings.EqualFold(strings.TrimSpace(os.Getenv("LD_SCHEMA_MIGRATE")), "off")
	prepareStart := time.Now()
	var migrateDur, seedDur, dataDur time.Duration
	if err := db.WithMigrationLock(gdb, func() error {
		if schemaMigrateOff {
			if err := db.VerifySchema(gdb); err != nil {
				return fmt.Errorf("schema 校验: %w", err)
			}
			if err := db.VerifyIndexesStrict(gdb); err != nil {
				return fmt.Errorf("索引校验: %w", err)
			}
		} else {
			t := time.Now()
			if err := db.AutoMigrate(gdb); err != nil {
				return fmt.Errorf("表结构迁移: %w", err)
			}
			migrateDur = time.Since(t)
		}
		seedStart := time.Now()
		if err := db.Seed(gdb); err != nil {
			return fmt.Errorf("种子数据: %w", err)
		}
		// 出厂预设（现网导出的 5 组 + 代码策展的方舟组）：独立开关 LD_BUILTIN_PRESETS、
		// 每组独立幂等标记，模型与渠道默认停用、渠道空密钥；出厂渠道上的绑定默认启用，
		// 运营填密钥 + 启渠道 + 启模型三步即可用（绑定不需要再单独开）。
		// 必须在 AutoMigrate / Seed 之后（依赖 vendors 与 models 表）。
		if err := presets.Seed(gdb); err != nil {
			return fmt.Errorf("内置厂商预设: %w", err)
		}
		// 存量内置能力校正（一次性）：只修正 updated_by=0 的 Ark 内置规则，
		// 补 image_layer / 去掉误带的 image_group；管理台保存过的规则不动。
		if err := presets.ReconcileBuiltinCapabilities(gdb); err != nil {
			return fmt.Errorf("内置能力校正: %w", err)
		}
		// 认领存量行（一次性）：老库升级时只复用不新建，若不补 preset_group，
		// Seed 会把这些行当成「运营自建」，跨组共享模型的绑定从此补不上。
		// 只补标记、不改业务字段；模型必须确实绑在该渠道上才认领。
		if err := presets.Adopt(gdb); err != nil {
			return fmt.Errorf("内置预设认领: %w", err)
		}
		// 内置渠道官网校正（一次性）：官网由出厂预设固定，存量库里的旧域名/旧推广位
		// 必须与新代码一致。只改 preset_group 命中的行，运营自建渠道不动。
		if err := presets.SyncBuiltinChannelWebsites(gdb); err != nil {
			return fmt.Errorf("内置渠道官网校正: %w", err)
		}
		// 音乐/写词角色校正（一次性）：必须在 Adopt 之后，先认领 preset_group 再按组筛选。
		if err := presets.ReconcileBuiltinMusicCapabilities(gdb); err != nil {
			return fmt.Errorf("内置音乐能力校正: %w", err)
		}
		// 千问音频能力校正（一次性）：把内置 TTS 模型音色升级为 voicecatalog 出厂目录。
		if err := presets.ReconcileQwenAudioCapabilities(gdb); err != nil {
			return fmt.Errorf("千问音频能力校正: %w", err)
		}
		// 音乐 tags 参数补全（一次性）：云端音乐契约新增风格标签，存量内置模型
		// 追加 extra_params 后重建；只追加字段，不改管理台保存过的规则。
		if err := presets.ReconcileBuiltinMusicTagsParam(gdb); err != nil {
			return fmt.Errorf("内置音乐 tags 补参: %w", err)
		}
		// 像素矩阵校正（一次性）：旧版按长边公式生成的 gpt-image 默认矩阵会越界；
		// 只修正管理员从未保存过的内置行，不覆盖人工配置。
		if err := presets.ReconcileBuiltinImagePixels(gdb); err != nil {
			return fmt.Errorf("内置图片像素校正: %w", err)
		}
		seedDur = time.Since(seedStart)
		dataStart := time.Now()
		// 支付相关数据迁移（幂等）：回填 orders.expire_at 与支付身份、关闭不可支付订单、
		// 给存量库补齐 pay_channels 的 protocol 与虎皮椒渠道。必须在 LoadSystemConfig 之前，
		// 否则补齐的渠道进不了内存镜像。
		if err := db.RunMigrations(gdb); err != nil {
			return fmt.Errorf("数据迁移: %w", err)
		}
		// 渠道官网回填（一次性）：给 website 为空的存量渠道补上适配器默认官网。
		// 必须在 presets.Seed 之后（新装渠道自带官网，回填只处理存量），
		// 且与 MigrateChannelOptions 同级放在迁移锁内。
		if err := channelsvc.BackfillWebsites(gdb); err != nil {
			return fmt.Errorf("渠道官网回填: %w", err)
		}
		// 渠道私有配置清理（幂等）：删掉适配器已不认识的废弃键。
		// 必须紧跟在 RunMigrations 之后、开始服务之前 —— 放在业务启动后会有一段
		// "配置脏、请求全 503"的窗口；放在 AutoMigrate 之前则表可能还不存在。
		// 失败不阻断启动：清理失败是"某条配置仍需人工处理"，不是"服务不能提供"。
		optRep, optErr := channelsvc.MigrateChannelOptions(gdb, false)
		if optErr != nil {
			logger.L().Error("渠道私有配置清理失败（服务继续启动）", zap.Error(optErr))
		} else {
			channelsvc.LogChannelOptions(optRep)
		}
		// 启动体检：清理后仍有不合法的配置时逐条报错（不阻断启动）。
		// 没有这一步，脏配置要等到第一个真实请求才暴露，且表现是「整渠道 503」。
		if audit, aerr := channelsvc.AuditAdapterOptions(gdb); aerr != nil {
			logger.L().Warn("渠道私有配置体检失败（服务继续启动）", zap.Error(aerr))
		} else {
			channelsvc.LogOptionsAudit(audit)
		}
		// 能力规则 kind 回填（幂等）：修复历史配置中缺失/错误的 rules.kind，避免管理台按空 kind 误判模态。
		if err := contractderive.ReconcileRuleKinds(gdb); err != nil {
			log.Warn("回填能力规则 kind 失败（服务继续启动）", zap.Error(err))
		}
		// 能力规则语种标签回填（幂等）：为存量规则补全规范中文标签并重编译契约。
		if err := contractderive.ReconcileLanguageLabels(gdb); err != nil {
			log.Warn("回填能力规则语种标签失败（服务继续启动）", zap.Error(err))
		}
		// 补齐缺失模型契约（幂等）：修复历史路径（AI 提案创建模型/改绑定未重编译）留下的缺口。
		// 单条失败只记 WARN，不阻断启动；下一次启动或管理台保存会继续尝试。
		if err := contractderive.BackfillMissing(gdb); err != nil {
			log.Warn("补齐缺失模型契约失败（服务继续启动）", zap.Error(err))
		}
		dataDur = time.Since(dataStart)
		return nil
	}); err != nil {
		log.Fatal("数据库准备失败（迁移/种子），拒绝启动", zap.Error(err))
	}
	log.Info("启动准备完成",
		zap.Duration("prepare_total", time.Since(prepareStart)),
		zap.Duration("migrate", migrateDur),
		zap.Duration("seed", seedDur),
		zap.Duration("data", dataDur),
		zap.Bool("schema_migrate_off", schemaMigrateOff))
	// system_config 必须在文档站准备**之前**加载：发布闸门要用站点域名白名单
	// （`E_EXTERNAL_HOST` 允许的 host 来自这里），晚一步就会把合规的站内地址判成外链。
	if cfg, err := db.LoadSystemConfig(gdb); err != nil {
		// Error 而不是 Warn：内存镜像里没有 storage 时，写路径会直接 503 拒绝，
		// 绝不回落本地磁盘。运维需要立刻知道「现在传不了文件」，而不是从用户投诉里发现。
		log.Error("加载 system_config 失败：存储写入位置未确定，上传/产物转存将 503（不会回落本地磁盘），请检查数据库与配置行",
			zap.Error(err))
	} else {
		conf.System().Reload(cfg)
		log.Info("system_config 已加载", zap.Int("keys", len(cfg)))
	}
	// 文档站准备放到**监听之前同步执行**：它只做 SELECT/INSERT（无网络），
	// 换来「端口一通，文档就是完整的」——异步预热会让最初几分钟的 /docs 缺页，
	// 而这种缺页在监控上表现为「文档站时好时坏」，最难归因。
	//
	// 多副本：内部用 advisory lock，只有抢到锁的实例写库，其余实例直接跳过
	// （读路径不依赖这把锁，数据由写它的实例负责）。
	// 纯 API 节点没有文档站，跳过。
	if env.IsAPIMode() {
		log.Info("纯 API 节点：跳过文档站准备（文档站不对外提供）")
	} else {
		prepareDocs(gdb)
	}
	// L2 规格解析器接入 relay 注册表：渠道以 `adapter_id = spec:<slug>` 引用规格。
	// 必须在开始服务前装配（否则首批请求会在选路期把所有规格渠道判成"适配器未注册"）。
	specsvc.Install()

	// 计价体检：档位价填成元 / 填成小数时 spec_prices 解不出来，全链路不报错但账单会错。
	if bad, err := billing.UnparsableSpecModels(db.DB); err != nil {
		log.Warn("检查模型计价配置失败", zap.Error(err))
	} else if len(bad) > 0 {
		log.Error("以下模型的档位价无法解析（价格必须是整数微，不能填元或小数）：文档不会显示档位，下单也会命中不到价格",
			zap.Strings("models", bad))
	}

	// 生产环境若仍存在 .env 文件，提示移除：它会被同 UID 的进程直接读取。
	if env.AppEnv != "dev" {
		if _, statErr := os.Stat(".env"); statErr == nil {
			log.Warn("生产环境检测到 .env 文件，请移除（同 UID 的进程可能读取其中的密钥）")
		}
	}

	// Redis 不可用仅降级（限流与 leader 锁跳过），不阻断启动
	db.InitRedis(env.RedisAddr, env.RedisPassword, env.RedisDB)
	// 清单结论跨副本共享：非 leader 副本也能回答"有没有更新"。
	// Redis 不可用时 Load/Store 静默降级，行为退回进程内缓存。
	releasecheck.Shared().SetCache(releasecheck.RedisCache{Client: db.RDB})
	// Worker 运行态与 Redis 可用性指标：读既有快照/标志，不引入第二套状态。
	worker.RegisterMetrics()
	metrics.RegisterGaugeFunc(metrics.NameRedisReady, func() float64 {
		if db.RedisReady() {
			return 1
		}
		return 0
	})

	// 写入位置与指标：一条日志 + 两个抓取时指标，回答「现在到底写哪、能不能写」。
	storage.LogEffective()
	storage.RegisterMetrics()
	// 多节点共库时本地磁盘存储必然出错：对象只落在写入的那台机器上，
	// 其它节点读同一个 key 会 410。单机部署不受影响（默认 LD_CLUSTER_MODE=0）。
	//
	// 只在启动时判一次：运行期把 active 热切回 none 属于运维主动操作，
	// 由管理台的存储页与 LogEffective 负责回显，不在写路径上加闸
	// （那会让每一次上传都多一次配置解析，且把"配置错"变成"上传 503"）。
	if env.ClusterMode {
		backend, _, _, ok := storage.Effective()
		switch {
		case !ok:
			log.Fatal("集群模式已开启，但读不到存储配置（system_config.storage）：请检查数据库与配置行；单机部署请设 LD_CLUSTER_MODE=0")
		case backend == "none":
			log.Fatal("集群模式已开启，但写入位置仍是本地磁盘（storage.active=none）：多节点共库时对象只落在一台机器上，其它节点读取必然 410。" +
				"请先在管理台把存储切到已配置的 oss/cos/s3 并确认可写；单机部署请设 LD_CLUSTER_MODE=0")
		}
	}
	// 本地/测试环境配了公网 API 地址的预警（P1）：/f/ 直链 origin 会指向
	// 生产域名，上游回取素材必然失败——此前日志里没有任何线索，排障全靠猜。
	if w := siteurl.PublicBaseMisfitWarning(env.AppEnv); w != "" {
		log.Warn(w)
	}

	// 配置热更新订阅者（S10）：每次保存后记录变更键集；各消费方按需直接热读内存镜像。
	conf.System().Subscribe(func(changed []string) {
		log.Info("system_config 已热更新", zap.Int("keys", len(changed)), zap.Strings("changed", changed))
		// site 键变化时复查基址错配：本地开发在管理台临时填生产域名排障后忘改，
		// 是这条预警最常见的触发路径，光启动时查一次会漏掉。
		if w := siteurl.PublicBaseMisfitWarning(env.AppEnv); w != "" {
			for _, k := range changed {
				if k == "site" {
					log.Warn(w)
					break
				}
			}
		}
		// storage 变更后重打一次写入位置：这是"我刚改完，到底生效了没"的唯一回执。
		for _, k := range changed {
			if k == "storage" {
				storage.LogEffective()
				break
			}
		}
	})

	// 认证策略闸门：必须在开始服务之前。
	//
	// 带着矛盾配置启动的表现是「注册永远 400 / 所有人都登不上」，而日志里
	// 没有任何线索 —— 与其这样，不如直接起不来。检查项：认证配置键齐全、
	// 会话 TTL 自洽、注册要求联系方式验证时渠道**真的能发信**（传 verify.Ready，
	// 而不是只看 enabled 布尔：开关亮着但 SMTP 参数为空时发信必然失败）。
	//
	// 纯 API 节点没有注册与登录入口，这项校验只会带来误伤：SMTP 抖动一次就
	// 拒绝启动一台根本不发信的机器。跳过并留一行日志，避免"为什么没校验"要靠猜。
	if env.IsAPIMode() {
		log.Info("纯 API 节点：跳过注册/会话策略校验（本机没有注册与登录入口）")
	} else if err := authcfg.Validate(verify.Ready); err != nil {
		log.Fatal("认证策略配置不合法，拒绝启动", zap.Error(err))
	}

	// 强制管理员 2FA 的自锁预警。
	//
	// 刻意**不拒绝启动**（与最初方案相反）：库里一个已绑定的管理员都没有时，
	// 拒绝启动会让服务永远起不来 —— 而管理员重新绑定恰恰需要服务在跑
	// （绑定页走 /api/portal/auth/mfa/setup，不在 /admin/** 下）。
	// 所以这里的正确处置是「响一声」，让运维立刻看到，而不是把系统钉死。
	//
	// 纯 API 节点没有管理台，这条告警只会制造噪声（且触发一次多余的 DB 查询）。
	if !env.IsAPIMode() && authcfg.MFAPolicy() == authcfg.MFAPolicyRequiredForAdmin {
		var bound int64
		if err := gdb.Raw(`
			SELECT count(*) FROM users u
			JOIN user_mfa m ON m.uid = u.id AND m.enabled = true
			WHERE u.role = 0 AND u.status = 1 AND u.deleted_at IS NULL`).Scan(&bound).Error; err != nil {
			log.Warn("检查管理员二次验证绑定情况失败", zap.Error(err))
		} else if bound == 0 {
			log.Error("auth_mfa.policy=required_for_admin，但没有任何已绑定的在任管理员：管理台当前对所有人 403。" +
				"请让管理员登录后访问 /mfa/setup 完成绑定；若密钥已丢失，用 `lingdong-implant reset-mfa -username <名>` 重置")
		}
	}

	// 认证事件写入协程：异步批量落库，绝不阻断登录。
	authevent.Start()
	defer authevent.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Redis 健康周期重检（P2-18）：启动时 Ping 一次不够——启动时 Redis 未就绪会永久降级，
	// 运行中 Redis 挂掉则每个请求都去等一个死连接。30s 探测一次，成功即恢复。
	db.StartRedisHealthProbe(ctx, 15*time.Second)

	// 多实例配置一致（P1-8）：pub/sub 实时同步 + 30s 轮询兜底。
	// InvalidateLocalCache 是**不带广播**的版本，避免两个实例互相触发无限循环。
	configsync.SetPricingInvalidator(pricing.InvalidateLocalCache)
	configsync.SetManifestInvalidator(contract.InvalidateLocal)
	configsync.SetAppInvalidator(appsvc.InvalidateAppPublic)
	configsync.Start(ctx)

	// 规格缓存巡检（多副本兜底）：pub/sub 丢消息时，注册表里的旧规格实例会一直留着。
	// 定期把本机规格缓存全清，让下一次请求重新解析（代价：每个在用规格每分钟一次读库）。
	specsvc.Watch(ctx, time.Minute)

	mgr := worker.NewManager(worker.Jobs())
	mgr.Start(ctx)

	// 只设读头部与空闲超时，**绝不设 ReadTimeout / WriteTimeout**：
	// 同步图像桥接要为一个请求等上游 780s（gpt-image 实测 540s），
	// 任何整体写超时都会把正在出图的请求半路切断 —— 那正是本次故障的另一半成因。
	//
	// ReadHeaderTimeout 必须有：compose 把 8080 直接映射到宿主机，
	// 绕过 nginx 时没有任何东西挡 Slowloris（慢速发头部占满 goroutine）。
	srv := &http.Server{
		Addr:              env.ListenAddr,
		Handler:           router.New(),
		ReadHeaderTimeout: 15 * time.Second,
		// 读超时（含请求体）——此前刻意留空，理由是"怕掐断 SSE"，
		// 但这个理由不成立：Go 的 ReadTimeout 只是**读**截止时间，
		// 不影响 handler 往外写的时长，SSE 的长连接写多久都不会被它打断。
		//
		// 真机压测（F7）确认了代价：声明 Content-Length: 4096 却只发 10 字节，
		// 连接被保持 25s 以上没有任何响应 —— 无需认证就能用慢 body 占满连接数。
		// 默认 120s：正常请求（含大文件上传）远用不到，慢速攻击最多占 2 分钟。
		// LD_HTTP_READ_TIMEOUT=0 可关掉（例如排查长轮询问题时）。
		ReadTimeout: httpReadTimeout(),
		IdleTimeout: 120 * time.Second,
		// 头部上限：Go 默认 1 MiB，等于「一个未认证请求就能让我们分配 1 MiB」。
		// 32 KiB 远超正常请求（Bearer + Cookie + UA 合计不到 4 KiB），
		// 又高于 nginx 默认的 large_client_header_buffers（8k×4），不会误杀。
		MaxHeaderBytes: 32 << 10,
	}
	// 本地开发：把更新执行器作为子进程拉起（生产由 systemd 常驻，不走这里）。
	//
	// 放在监听之前：执行器一启动就开始领任务，而它只碰 release_* 表 ——
	// 那些表在监听之前已经迁移完，不会读到缺列。
	// 它必须是**独立进程**：切换要杀掉后端并替换它的二进制，"新版起不来"时
	// 得有人活着做回滚，进程内的 goroutine 做不到。
	upgrader.Supervise(env)

	go func() {
		log.Info("HTTP 服务启动", zap.String("addr", env.ListenAddr), zap.String("env", env.AppEnv))
		backoff := time.Second
		for {
			err := srv.ListenAndServe()
			if err == nil || errors.Is(err, http.ErrServerClosed) {
				return
			}
			// 临时资源类错误（如 FD 瞬时耗尽）退避重试，避免直接杀进程导致全站断连。
			if te, ok := err.(interface{ Temporary() bool }); ok && te.Temporary() {
				log.Warn("HTTP 服务临时错误，退避重试", zap.Error(err), zap.Duration("after", backoff))
				time.Sleep(backoff)
				if backoff < 30*time.Second {
					backoff *= 2
				}
				continue
			}
			log.Fatal("HTTP 服务异常退出", zap.Error(err))
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit
	log.Info("收到退出信号，开始优雅关闭")

	// 顺序不可反：**先停 HTTP 再停 Worker**。
	//
	// 反过来的话，Worker 已停（不再轮询/结算）而 HTTP 还在收新请求：
	// 新提交的任务只会被冻结、永远不会被推进，直到下一个实例接手
	// （任务轮询节拍 5s，但 leader 锁要等 TTL 60s 过期，最迟约 90s）。
	// 先停入口再排空后台，才是"不再产生新工作、把已有工作做完"。
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), httpShutdownBudget())
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("HTTP 服务关闭失败", zap.Error(err))
	}
	// Worker 的退出等待有自己的上限（LD_TASK_DRAIN，默认 30s），不能被上面 30s 的
	// HTTP 超时 ctx 掐断，因此用独立的挂钟预算。
	mgr.Stop()
	// 预检失败记录是异步批量写的：HTTP 停了但队列里可能还有尾巴，
	// 这里排空一次再退出（最长 5s，失败只丢观测数据，不影响账务）。
	calllog.Flush()
	log.Info("已退出")
}

// prepareDocs 在监听之前把文档站准备好：出厂种子（含模型族）→ 体检。
//
// 全部动作幂等：契约版本没变时不会改动任何已有行，第二次启动 0 新增 0 变更。
// 文档的能力事实来自 model_contracts，播种内部已经做完「逐篇体检、通过即发布」，
// 所以体检只用于事后观测。
func prepareDocs(gdb *gorm.DB) {
	log := logger.L()

	// 只允许一个实例做这套重算：双副本同时冷启动时，两份同样的 INSERT 只会互相等锁。
	// 拿不到锁直接跳过 —— 这些动作幂等，另一个实例做完效果完全一样。
	lock, ok, err := db.TryAdvisoryLock(gdb, db.DocsWarmLockID)
	if err != nil {
		log.Warn("文档准备：获取单实例锁失败，本机跳过", zap.Error(err))
		return
	}
	if !ok {
		log.Info("文档准备：另一实例正在执行，本机跳过")
		return
	}
	defer lock.Release()

	if rep, err := docdocs.SeedDocs(); err != nil {
		log.Error("写入文档出厂种子失败（文档站会缺页）", zap.Error(err))
	} else {
		log.Info("文档出厂种子已就绪（只补缺页，已存在的内容不改）",
			zap.Int("new_sections", rep.Sections),
			zap.Int("new_nodes", rep.Nodes), zap.Int("new_endpoints", rep.Endpoints),
			zap.Int("fields", rep.Fields), zap.Int("skipped", rep.Skipped),
			zap.Int("damaged_drafts", len(rep.Damaged)))
		// 本次新建了节点 = 内容来自当前代码，旧版本的重播迁移不必再补跑。
		// 不标记的话，全新部署会在后续每次启动逐个补跑重播（删掉并重建页面），
		// 运营在这期间对这些页面的编辑会被覆盖。
		if rep.Nodes > 0 {
			if err := db.MarkDocsReplaysApplied(gdb); err != nil {
				log.Warn("标记文档重播迁移失败（下次启动会补跑一次）", zap.Error(err))
			}
		}
	}
	// 全站体检只用于事后观测，放到后台执行：它在文档量增长/低配主机上耗时
	// 可达十几秒甚至更久，同步跑会拖慢端口就绪（升级期间表现为健康检查长时间
	// 失败）。种子已在上方同步完成，因此不会影响「端口一通文档即完整」。
	go func() {
		probs := docdocs.CheckAll()
		blocking := 0
		for _, p := range probs {
			if p.Blocking {
				blocking++
			}
		}
		if blocking == 0 {
			log.Info("文档体检通过", zap.Int("problems", len(probs)))
		} else {
			log.Error("文档体检有阻断项（这些条目现在不可发布/不可见）",
				zap.Int("blocking", blocking), zap.Int("problems", len(probs)))
			for i, p := range probs {
				if !p.Blocking {
					continue
				}
				if i >= 10 {
					break
				}
				log.Error("文档体检", zap.String("code", p.Code),
					zap.String("field", p.Field), zap.String("msg", p.Message))
			}
		}
	}()

	// 卡在 applying 的提案：进程崩溃会让它永久不可操作，启动时落成失败终态。
	if n := agent.RecoverApplying(context.Background(), 5*time.Minute); n > 0 {
		log.Warn("有提案卡在应用中，已置为失败（可重新生成）", zap.Int64("count", n))
	}
}
