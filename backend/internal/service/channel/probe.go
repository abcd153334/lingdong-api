package channel

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"strconv"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/channelkeys"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/keyhealth"
)

// Test 执行连通测试（启用态与停用态都可测）。
//
// 为什么允许测停用渠道：运营的正常顺序是「填密钥 → 测通 → 再启用」。
// 要求先启用才能测，等于让一个自己都没验证过的渠道先接上流量；
// 而「不启用就不给测」还会把空 key 的配置问题藏到他点启用的那一刻。
func Test(ctx context.Context, id uint64) (*TestResult, error) {
	c, err := get(id)
	if err != nil {
		return nil, err
	}
	// 手动测试保持原语义：整池逐把试，用请求自己的 ctx（HTTP 超时会兜住）。
	// allowProbeUnsupported=true：上游没有 /models 时按“可达但未验证鉴权”警告放行。
	return connectivity(ctx, c, 0, 0, true)
}

// Probe 执行连通探测（供熔断恢复 Worker 使用）：不做启用态前置校验，其余同 Test。
//
// 必须严格：探测的唯一职责是判断“渠道是否真的能恢复”，
// 不能把“404 未验证鉴权”当成成功，否则鉴权已坏的渠道会被重新放回选路池。
func Probe(ctx context.Context, id uint64) (*TestResult, error) {
	c, err := get(id)
	if err != nil {
		return nil, err
	}
	return connectivity(ctx, c, 0, 0, false)
}

// probeMaxKeys 是一轮探测最多尝试的密钥数。
//
// 为什么不是 1 把：原来的 5s 总超时 + 只试第一把，等于「渠道一旦因为某把 key 失效
// 被熔断，就再也探不通」—— 熔断期间没有真实流量，那枚坏 key 的冷却早已过期，
// 于是一直排在第一位、一直被选中、一直失败，只能人工改库。
//
// 为什么不是全池：一把超时 5s，10 把全坏就是 50s，会白占一轮预算里的并发槽。
// 配合 scanEntries（冷却中的排后）与「鉴权失败即冷」，最坏 ceil(n/5)+1 轮收敛。
const probeMaxKeys = 5

// ProbeOne 用最多 probeMaxKeys 枚密钥探测渠道可达性。
func ProbeOne(ctx context.Context, id uint64) (*TestResult, error) {
	c, err := get(id)
	if err != nil {
		return nil, err
	}
	// 预算按「每把 5s × 最多 5 把」给：原来用 5s 罩整条，与"遍历可用 key"直接矛盾 ——
	// 第一把超时就把整轮判死，剩下的 key 一次都没试过。
	ctx, cancel := context.WithTimeout(ctx, probeKeyTimeout*probeMaxKeys)
	defer cancel()
	return connectivity(ctx, c, probeMaxKeys, probeKeyTimeout, false)
}

// probeOutcome 是单次探测结果的分类（纯函数输出，便于单测）。
type probeOutcome struct {
	success bool
	warning string
	// stop 表示“不是 key 的问题，本轮直接结束”：手动测试的 probe-unsupported
	// 与严格探测的 probe-unsupported 都属于这一类，只是 success 不同。
	stop bool
}

// classifyProbeError 区分「成功」「无模型列表」「普通错误」。
//
// 手动测试允许把 probe-unsupported 当成功 + 警告；
// 熔断恢复探测必须把它当失败（stop=true, success=false），不能恢复渠道。
func classifyProbeError(err error, allowProbeUnsupported bool) probeOutcome {
	if err == nil {
		return probeOutcome{success: true}
	}
	var probeErr *relay.ProbeUnsupportedError
	if errors.As(err, &probeErr) {
		if allowProbeUnsupported {
			return probeOutcome{success: true, warning: "上游未提供模型列表，未验证鉴权", stop: true}
		}
		return probeOutcome{stop: true}
	}
	return probeOutcome{}
}

// connectivity 是 Test/Probe 共用主体：遍历密钥池测试并把结果落入 channels.health。
// maxKeys>0 时最多尝试 maxKeys 枚；perKey>0 时每枚单独限时（0 = 共用调用方 ctx）。
//
// allowProbeUnsupported 区分两种调用方：
//   - 手动 Test：true，上游没有 /models 时记成功 + Warning；
//   - 熔断恢复 Probe/ProbeOne：false，同样响应必须记失败，不能恢复渠道。
func connectivity(ctx context.Context, c *model.Channel, maxKeys int, perKey time.Duration, allowProbeUnsupported bool) (*TestResult, error) {
	adapter, ok := relay.GetAdapter(c.AdapterID)
	if !ok {
		return nil, ErrNoAdapter
	}
	// **先过滤再截断**（顺序不能反）：先截断的话，maxKeys=1 的熔断恢复探测
	// 永远只拿到池子里第一把 —— 它可能正好是禁用/坏掉的那把，于是探测永远失败，
	// 渠道一旦熔断就再也恢复不了（只能人工改库）。
	usable := usableEntries(c)
	if len(usable) == 0 {
		// 必须让运营看到是哪种"没有可用密钥"（空/全禁用/全坏），
		// 这个错误在启用时会被再拦一次（SetStatusTx），两处文案必须指同一个动作。
		total, _, broken := keyStats(c)
		msg := "密钥池为空，请先填写 API KEY"
		switch {
		case total > 0 && broken > 0:
			msg = "全部密钥无法解密（加密主密钥可能已变更），请重新填写 API KEY"
		case total > 0:
			msg = "全部密钥已被禁用，请至少启用一把"
		}
		return nil, &relay.ConfigError{Field: "keys", Scope: "渠道", Msg: msg}
	}

	order := scanEntries(ctx, c.ID, usable, c.MultiKeyMode)
	if maxKeys > 0 && len(order) > maxKeys {
		order = order[:maxKeys]
	}
	start := time.Now()
	var lastErr error
	var warning string
	hit := -1
	var hitEntry channelkeys.Entry
	for _, e := range order {
		// 必须走统一构造函数：否则连通测试不走自定义鉴权头 / 路径覆盖，
		// 配了声明式配置的渠道会「测试一直失败」，运营会误判渠道坏了。
		cfg := relay.ChannelConfigFor(c, e.Plain)
		kctx, kcancel := ctx, context.CancelFunc(func() {})
		if perKey > 0 {
			kctx, kcancel = context.WithTimeout(ctx, perKey)
		}
		err := adapter.Test(kctx, cfg)
		kcancel()
		out := classifyProbeError(err, allowProbeUnsupported)
		if out.success {
			// 探通（或手动测试允许的“无模型列表”）：清掉冷却，标记命中。
			keyhealth.Clear(ctx, c.ID, e.ID)
			hit, hitEntry = e.Index, e
			warning = out.warning
			lastErr = nil
			break
		}
		if out.stop {
			// 上游没有模型列表且当前是严格探测：不是 key 的问题，直接判本轮失败。
			lastErr = err
			break
		}
		// 普通错误：只有「上游明确说这枚 key 没权限」才冷它。
		//
		// 探活是熔断渠道唯一的观察者：不冷的话，一枚坏 key 会让每一轮都从它开始，
		// 试满 probeMaxKeys 把就整轮判死，渠道永不自愈。
		relay.CoolKeyIfAuth(c, relay.KeyRef{Key: e.Plain, Index: e.Index, ID: e.ID}, err)
		lastErr = err
		continue
	}

	// P2-10：健康快照是「读-改-写」的 JSONB，原先没有任何并发保护：
	// 手动测试与熔断探测 Worker 同时命中同一渠道时后写者会覆盖前者的计数
	// （表现为 fail_rate 忽大忽小、探测恢复判断被吃掉）。这里用行锁把更新串行化。
	if err := db.DB.Transaction(func(tx *gorm.DB) error {
		var row model.Channel
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", c.ID).First(&row).Error; err != nil {
			return err
		}
		h := applyTestResult(decodeHealth(row.Health), lastErr, time.Now())
		return tx.Model(&model.Channel{}).Where("id = ?", c.ID).Update("health", model.MustJSON(h)).Error
	}); err != nil {
		return nil, err
	}

	res := &TestResult{OK: hit >= 0, KeyIndex: hit, KeyCount: keyCount(c.Keys),
		LatencyMS: time.Since(start).Milliseconds(), Warning: warning}
	if res.OK {
		alias, _ := channelkeys.ParseMeta(c.KeyMeta).Effective(hitEntry.ID)
		res.KeyID, res.KeyAlias, res.KeyFingerprint = hitEntry.ID, alias,
			channelkeys.Fingerprint(hitEntry.Plain)
		name := alias
		if name == "" {
			name = "#" + strconv.Itoa(hit+1)
		}
		res.Message = fmt.Sprintf("连通正常（密钥 %s）", name)
	} else {
		res.Message = lastErr.Error()
	}
	return res, nil
}

// applyTestResult 是纯函数：按测试结果更新健康度快照（便于单测）。
func applyTestResult(h Health, err error, now time.Time) Health {
	h.LastTestAt = &now
	if err == nil {
		h.SuccessCount++
		h.LastError = ""
	} else {
		h.FailCount++
		h.LastError = err.Error()
	}
	if total := h.SuccessCount + h.FailCount; total > 0 {
		h.FailRate = math.Round(float64(h.FailCount)/float64(total)*10000) / 10000
	}
	return h
}

// usableEntries 返回可尝试的密钥条目（解密成功且未被禁用），保持原始顺序。
func usableEntries(c *model.Channel) []channelkeys.Entry {
	dec := channelkeys.Decrypt(c.Keys)
	meta := channelkeys.ParseMeta(c.KeyMeta)
	out := make([]channelkeys.Entry, 0, len(dec.Entries))
	for _, e := range dec.Entries {
		if !e.OK() {
			continue
		}
		if _, enabled := meta.Effective(e.ID); !enabled {
			continue
		}
		out = append(out, e)
	}
	return out
}

// scanEntries 给出探测/测试的尝试顺序。
//
// 两条规则，都是为了把有限的尝试次数花在更可能成功的 key 上：
//  1. 未冷却的排在前面 —— 冷却中的那几把大概率仍然是坏的（冷却正是"刚刚失败过"的标记）；
//  2. random 模式整体洗牌（与选路口径一致），polling 保持池序（与轮转口径一致）。
//
// 为什么不做游标轮转：那会引入第二份"轮到第几把"的状态，重启即丢，
// 而且与 relay.PickKey 的 Redis 游标形成两个真相源。靠"鉴权失败即冷却"
// 让坏 key 自己沉到队尾，是最小且收敛的做法。
func scanEntries(ctx context.Context, channelID uint64, entries []channelkeys.Entry,
	mode string) []channelkeys.Entry {
	if len(entries) < 2 {
		return entries
	}
	out := append([]channelkeys.Entry(nil), entries...)
	if mode == ModeRandom {
		rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	}
	ids := make([]string, 0, len(out))
	for _, e := range out {
		ids = append(ids, e.ID)
	}
	cooling := keyhealth.CoolingState(ctx, channelID, ids)
	if len(cooling) == 0 {
		return out
	}
	// 稳定分区：保序，只把冷却中的挪到后面。
	warm := make([]channelkeys.Entry, 0, len(out))
	cold := make([]channelkeys.Entry, 0, len(cooling))
	for _, e := range out {
		if _, ok := cooling[e.ID]; ok {
			cold = append(cold, e)
			continue
		}
		warm = append(warm, e)
	}
	return append(warm, cold...)
}
