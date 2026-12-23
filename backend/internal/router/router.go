// Package router 注册 HTTP 路由分组（step-00 §6.1）。
package router

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/conf"
	"lingdong-api/internal/controller"
	"lingdong-api/internal/gateway"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/relay"
	_ "lingdong-api/internal/relay/adapters" // 注册内置渠道适配器（openai 等）
	"lingdong-api/internal/service/task"
	"lingdong-api/internal/webui"
)

// validateTrustedProxies 拒绝会让 X-Forwarded-For 完全可控的网段。
//
// 规则（v4 / v6 各一条）：整体网段（/0）与超大网段（v4 < /16、v6 < /48）都不接受。
// 真实部署里反代只会是"某台机器 / 某个内网段"，写成 /8 或 /0 一定是配错了，
// 而配错的后果不是"多信任了几台机器"，是**任何人都能自称任意 IP**。
func validateTrustedProxies(list []string) error {
	for _, raw := range list {
		_, ipnet, err := net.ParseCIDR(raw)
		if err != nil {
			// 纯 IP 不带掩码：gin 会当 /32（或 /128）处理，是合法的
			if net.ParseIP(raw) != nil {
				continue
			}
			return fmt.Errorf("%q 不是合法的 IP 或 CIDR", raw)
		}
		ones, bits := ipnet.Mask.Size()
		if ones == 0 {
			return fmt.Errorf("%q 信任所有来源，等于关闭 IP 校验", raw)
		}
		if bits == 32 && ones < 16 {
			return fmt.Errorf("%q 网段过宽（v4 需 ≥ /16）", raw)
		}
		if bits == 128 && ones < 48 {
			return fmt.Errorf("%q 网段过宽（v6 需 ≥ /48）", raw)
		}
	}
	return nil
}

// spaHandler 在包初始化时建好索引：内嵌产物只读一次，请求期不再遍历 embed.FS。
var spaHandler = webui.Handler()

// New 构造 Gin 引擎并注册全局中间件与路由分组。
func New() *gin.Engine {
	r := gin.New()
	// 必须先声明信任哪些代理，再注册任何路由。
	//
	// gin 默认信任所有代理，此时 `c.ClientIP()` 会把 X-Forwarded-For 整条链都当作可信
	//（解析规则：从右往左取第一个不受信任的地址，全部可信时取最左）—— 于是任何请求
	// 自带一个头就能自称任意 IP。而本项目把 IP 当作安全边界：API KEY 的来源白名单
	//（ipAllowed）、全站限流分桶、/f 直链限流都读它。不收敛等于这三道闸同时失效。
	//
	// 默认**不信任任何代理**（直连部署最常见，也是最安全的一档）；
	// 部署在 nginx/SLB 后面时用 LD_TRUSTED_PROXIES 显式声明（逗号分隔 CIDR/IP）。
	var trusted []string
	for _, p := range strings.Split(conf.EnvConfig().TrustedProxies, ",") {
		if p = strings.TrimSpace(p); p != "" {
			trusted = append(trusted, p)
		}
	}
	// 过宽的网段直接拒绝启动：`0.0.0.0/0` / `::/0` 等于信任任何来源，
	// 于是 `X-Forwarded-For` 可被任意伪造，而它是 IP 白名单、全站限流分桶、
	// 登录失败锁定、/f 直链限流四道闸的共同输入。
	// 只留注释劝阻是不够的 —— 一个字符的配置错误就能让这四道闸同时失效。
	if err := validateTrustedProxies(trusted); err != nil {
		panic("LD_TRUSTED_PROXIES 配置非法: " + err.Error())
	}
	if err := r.SetTrustedProxies(trusted); err != nil {
		// 非法 CIDR 直接 panic：带病启动的表现是"限流与白名单按错的值分桶"，
		// 比启动失败难查得多。
		panic("LD_TRUSTED_PROXIES 配置非法: " + err.Error())
	}
	// Recover 必须最先：守卫里的任何 panic 都不该带走进程。
	r.Use(middleware.Recover())
	// 在途计数放在 Recover 之后：panic 展开时 defer 仍会减计数。
	r.Use(middleware.TrackInflight())
	// 纯 API 节点：在 CORS 之前裁剪对外面。
	//
	// 必须在注册任何路由之前调用 Use —— gin 的全局中间件只作用于**之后**注册的路由
	// 与 NoRoute 兜底；挂在后面等于对已注册的 /api/portal 不生效。
	// 放在 CORS 之前：被拒绝的路径不该回跨域头（否则浏览器把 404 读成跨域失败）。
	if conf.EnvConfig().IsAPIMode() {
		r.Use(middleware.APISurfaceOnly())
	}
	r.Use(middleware.CORS(), middleware.Gzip(), middleware.BodyLimit(), middleware.GatewayMetrics())
	// 方法错（路径存在）单独一条：不开启时 gin 会把它折进 NoRoute，
	// 于是「对 /v1/chat/completions 用了 GET」被答成「地址不存在」。
	r.HandleMethodNotAllowed = true
	r.NoMethod(func(c *gin.Context) {
		// /v1beta 的 405 必须是 Gemini 形状：SDK 按 status 字符串分支，
		// 拿到 OpenAI 的 error.type 只会显示"未知错误"。
		if strings.HasPrefix(c.Request.URL.Path, "/v1beta/") {
			gateway.SetFormat(c, apidoc.ProtocolOfRequestPath(c.Request.URL.Path))
			gateway.MethodNotAllowed(c)
			return
		}
		if strings.HasPrefix(c.Request.URL.Path, "/v1/") || strings.HasPrefix(c.Request.URL.Path, "/suno/") {
			if c.Request != nil {
				gateway.SetFormat(c, apidoc.ProtocolOfRequestPath(c.Request.URL.Path))
			}
			gateway.MethodNotAllowed(c)
			return
		}
		response.FailDef(c, errs.MethodNotAllowed)
	})

	// 未匹配路由：/v1 走网关 404 兜底（兼容协议语义）、/f 走文件直链域（统一 410 语义），
	// 其余统一 404 平台信封。
	// （Gin 的 catch-all 与静态子路由同层会冲突，故用 NoRoute 前缀分发替代 v1/*path 通配。）
	//
	// NoRoute 也要挂入口链：未注册的 /v1/xxx 以前**不鉴权、不记访问日志**，
	// 于是任何人都能免费探测路径是否存在，而且出问题时连 request_id 都没有。
	// 顺序与 /v1 组一致（AccessLog → IngressFormat → Preflight → TokenAuth）；
	// TokenAuthIfProtocol 只对协议面生效，/f 与 /api 的未知路径仍是 404。
	r.NoRoute(
		middleware.AccessLog(),
		middleware.IngressFormat(),
		relay.PreflightRecorder(),
		middleware.TokenAuthIfProtocol(),
		func(c *gin.Context) {
			switch {
			case strings.HasPrefix(c.Request.URL.Path, "/v1beta/"):
				// 复用网关 404 兜底：它内部会按请求路径判定线格式（含 /v1beta 的静态前缀），
				// 因此这里不需要再设一次格式。
				relay.Handle(c)
			case strings.HasPrefix(c.Request.URL.Path, "/v1/"), strings.HasPrefix(c.Request.URL.Path, "/suno/"):
				// /suno 与 /v1 共用兜底：拼错的路径也必须得到 NewAPI 信封，
				// 否则客户端会把平台信封解析成"成功但 data 为空"，而不是"路径错了"。
				relay.Handle(c)
			case strings.HasPrefix(c.Request.URL.Path, "/f/"):
				controller.FileDirect(c)
			case strings.HasPrefix(c.Request.URL.Path, "/sf/"):
				controller.LongTermFileDirect(c)
			case c.Request.URL.Path == "/canvas" || strings.HasPrefix(c.Request.URL.Path, "/canvas/"):
				// Web 端已独立部署，服务端不再提供 /canvas/ 静态页。
				c.Status(http.StatusNotFound)
			default:
				// 最后才是前端页面：SPA 的深链（/admin/docs、/portal/keys…）都不在路由表里，
				// 由内嵌产物兜底。必须放在 /v1、/f 之后 —— 否则 API 拼错路径会被答成 200 + HTML。
				spaHandler(c)
			}
		},
	)

	// /api：门户（JWT）与管理面（JWT + role=0），业务端点 S2+ 落地
	api := r.Group("/api")
	api.Use(middleware.RateLimit(), middleware.Audit())
	portal := api.Group("/portal", middleware.UserAuth(), middleware.CSRF())

	mountPublic(r, api)
	mountPortal(api, portal)
	mountUserAPI(r, portal)
	mountWeb(r)
	adminGroup := mountAdmin(api)
	mountCanvas(r, adminGroup)
	mountGateway(r)

	return r
}

// tasksAPIEnabled 判断是否注册 /v1/tasks 读面（LD_TASKS_API=0 时关闭，仅作灰度回退手段）。
//
// 默认开启：不开的话非视频任务的产物对外不可达，属于「能力缺失」而不是「风险开关」。
func tasksAPIEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LD_TASKS_API"))) {
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

// registerInflightGauge 注册 task_inflight 与 http_inflight_requests 采集函数（只在 /metrics 开启时调用）。
//
// task_inflight 必须是「抓取时查库」而不是「进程内计数」：内存计数在重启后归零，
// 而库里 queued/running 的任务是真实存在的 —— 指标一旦长期偏离事实，告警就没人信了。
// 采集函数带 2s 超时：Prometheus 默认抓取超时 10s，一次慢查询不能把整个 /metrics 拖死。
//
// http_inflight_requests 则相反：它天然是进程内计数，读 middleware 的 atomic 即可（零查库）。
func registerInflightGauge() {
	metrics.RegisterGaugeFunc(metrics.NameTaskInflight, func() float64 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return float64(task.InflightCount(ctx))
	})
	metrics.RegisterGaugeFunc(metrics.NameHTTPInflight, func() float64 {
		return float64(middleware.HTTPInflight())
	})
}

// metricsTokenAuth 是 /metrics 的口令中间件。
//
// 口令不匹配或缺失一律回 404：403 等于确认「这里有个指标端点，只是口令不对」，
// 与「未配置口令就不挂载」的策略保持一致（对扫描器完全不可见）。
// 用常量时间比较，避免按字节回退的时间侧信道（写法与 controller.HoldProbe 一致）。
func metricsTokenAuth(token string) gin.HandlerFunc {
	return func(c *gin.Context) {
		// 空口令 fail-closed：ConstantTimeCompare("","") == 1，不加这一条空口令会变成放行。
		if token == "" {
			response.NotFound(c)
			c.Abort()
			return
		}
		got := strings.TrimSpace(c.GetHeader("X-Metrics-Token"))
		if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			response.NotFound(c)
			c.Abort()
			return
		}
		c.Next()
	}
}
