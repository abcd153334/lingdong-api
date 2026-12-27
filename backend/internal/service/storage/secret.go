package storage

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"go.uber.org/zap"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/pkg/crypto"
	"lingdong-api/internal/pkg/logger"
)

// Mask 是敏感字段的回显占位符；提交时字段值等于该串表示「保持原值不变」。
// 唯一常量定义在此，systemconfig.Mask 只是别名，避免两处常量漂移。
const Mask = "******"

// sealedPrefix 标记一个字段值已经被 Fernet 加密。
//
// 带前缀而不是"看能否解密"：Fernet token 与随机明文在形态上不可区分，
// 靠尝试解密判断会把「密钥已轮换」误判成「这是明文」，于是把密文当 AK 发出去。
const sealedPrefix = "enc:v1:"

// IsCredentialField 判定字段名是否为访问凭据。
//
// 这是**唯一判据**（命名约定），不分后端也不分用途：云存储的 secret_key、
// 支付渠道的 app_secret / private_key / api_v3_key 都靠它自动命中，
// 不需要再去某个列表里补一行（漏补的表现是凭据明文静静地躺在库里）。
//
// 同一个判据还驱动管理台脱敏（systemconfig.maskSensitive）：
// 「加密落库」与「回显打码」必须是同一批字段，否则打码的字段没加密、
// 或者加密的字段被回显成打码占位符后再提交回来 —— 两种都会丢掉真实凭据。
func IsCredentialField(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	switch {
	case strings.Contains(n, "secret"), strings.Contains(n, "password"),
		strings.Contains(n, "private_key"):
		return true
	case strings.HasPrefix(n, "access_key"), strings.HasSuffix(n, "_api_key"),
		n == "api_key", n == "api_v3_key", n == "key":
		return true
	case strings.HasSuffix(n, "_token"):
		return true
	}
	return false
}

// SealSecrets 把某个配置键下所有凭据字段加密后返回（幂等）。
//
// 幂等很重要：配置页会「取回打码值 → 原样提交」，还原后的值可能已经是密文；
// 不加前缀判断就会变成「密文的密文」，即使用正确主密钥也解不回来。
//
// 返回值 failed 是「加密失败的字段路径」：调用方**必须**据此中止保存，
// 因为失败时字段被置空（绝不落明文），照常写库等于把凭据清空。
func SealSecrets(key string, raw json.RawMessage) (json.RawMessage, []string, error) {
	return transformSecrets(key, raw, sealValue)
}

// UnsealSecrets 把某个配置键下所有凭据字段解密后返回（幂等）。
//
// 解密失败（换过 APP_ENCRYPTION_KEY）时把该字段**置空**并保留其余字段：
// 后续使用侧会报「缺少必填」并提示重新填写。
// 绝不能把密文当 AK/密钥继续用 —— 那会得到 403 鉴权失败或回调验签失败，
// 让人以为是权限/配置问题。
//
// 返回的 failed 是 `键.元素.字段` 形式的路径列表：调用方据此把
// 「凭据解不开」与「运营漏填」区分开（前者要检查主密钥，后者要重填）。
func UnsealSecrets(key string, raw json.RawMessage) (json.RawMessage, []string, error) {
	return transformSecrets(key, raw, unsealValue)
}

func sealValue(name, v string) (string, bool, bool) {
	if v == "" || strings.HasPrefix(v, sealedPrefix) {
		return v, false, false
	}
	// 脱敏占位符绝不能被封印落库：一旦写入库，后续 Unseal 无法区分真实密钥。
	if v == Mask || strings.Contains(v, Mask) {
		logger.L().Error("凭据字段含脱敏占位符，拒绝落库", zap.String("field", name))
		return "", false, true
	}
	master := crypto.FernetDerive(conf.EnvConfig().AppEncryptionKey)
	token, err := crypto.FernetEncrypt(master, []byte(v))
	if err != nil {
		// 加密失败**绝不落明文**：这是封印的唯一目的。置空并报 failed，
		// 由调用方中止本次保存；旧实现在这里保留原文并只打 Warn，
		// 等于「加密坏了就退回明文存」，且页面上看不出任何区别。
		logger.L().Error("凭据加密失败，已置空（本次保存将被拒绝，绝不落明文）",
			zap.String("field", name), zap.Error(err))
		return "", true, true
	}
	return sealedPrefix + token, true, false
}

func unsealValue(name, v string) (string, bool, bool) {
	if !strings.HasPrefix(v, sealedPrefix) {
		// 历史被写坏的占位符：不能当明文密钥继续用，置空并让上层提示重填。
		if v == Mask {
			logger.L().Error("凭据字段是脱敏占位符（历史损坏），按未配置处理，请重新填写",
				zap.String("field", name))
			return "", true, true
		}
		return v, false, false
	}
	master := crypto.FernetDerive(conf.EnvConfig().AppEncryptionKey)
	plain, err := crypto.FernetDecrypt(master, strings.TrimPrefix(v, sealedPrefix))
	if err != nil {
		logger.L().Error("凭据无法解密（APP_ENCRYPTION_KEY 可能已变更），请重新填写",
			zap.String("field", name), zap.Error(err))
		return "", true, true
	}
	return string(plain), true, false
}

// transformSecrets 是 Seal/Unseal 的共同实现：遍历该配置键**值**里的凭据容器。
//
// 入参 raw 是「该配置键的值」本身（storage 的对象 / pay_channels 的数组），
// 所以这里按 any 解码而不是 map —— 硬解成 map 会让数组形的键（pay_channels）
// 直接报「格式不合法」，而它其实完全合法。
//
// fn 返回 (新值, 是否改动, 是否失败)；失败的字段以 `键.元素.字段` 形式收集，
// 顺序排序以保证日志与测试稳定。
func transformSecrets(key string, raw json.RawMessage, fn func(name, v string) (string, bool, bool)) (json.RawMessage, []string, error) {
	if len(raw) == 0 {
		return raw, nil, nil
	}
	s, ok := scopeOf(key)
	if !ok {
		// 未登记 = 这个键里没有凭据，原样返回（不要用「猜」来兜底）。
		return raw, nil, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw, nil, err
	}
	if err := s.checkShape(v); err != nil {
		return raw, nil, err
	}
	targets := secretTargets(s, v)
	if len(targets) == 0 {
		return raw, nil, nil
	}
	changed := false
	var failed []string
	for _, t := range targets {
		for k, val := range t.obj {
			if !IsCredentialField(k) {
				continue
			}
			str, ok := val.(string)
			if !ok {
				continue
			}
			out, done, bad := fn(k, str)
			if bad {
				failed = append(failed, t.label+"."+k)
			}
			if done {
				t.obj[k] = out
				changed = true
			}
		}
	}
	sort.Strings(failed)
	if !changed {
		return raw, failed, nil
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw, failed, err
	}
	return out, failed, nil
}

// MaskValue 把敏感叶子替换成占位符（空值不脱敏：管理员据此判断字段是否已配置）。
func MaskValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if IsCredentialField(k) {
				if s, ok := val.(string); ok && s != "" {
					out[k] = Mask
					continue
				}
			}
			out[k] = MaskValue(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = MaskValue(val)
		}
		return out
	default:
		return v
	}
}

// RestoreSensitive 把提交上来的占位符还原成当前库里的原值。
//
// 数组按稳定 id 对齐而不是下标（支付渠道支持调序）；敏感字段值包含 Mask
// 但非精确相等属于前端拼接残留，直接报错；还原后的值若仍含 Mask（例如 prev
// 本身已损坏）同样报错，绝不让占位符落库。
func RestoreSensitive(next, prev any, path string) (any, error) {
	switch t := next.(type) {
	case map[string]any:
		pm, _ := prev.(map[string]any)
		for k, val := range t {
			if s, ok := val.(string); ok && s == Mask {
				if pm != nil {
					if pv, ok := pm[k]; ok {
						if ps, ok := pv.(string); ok && (ps == Mask || strings.Contains(ps, Mask)) {
							return nil, fmt.Errorf("敏感字段「%s.%s」原值已损坏，请重新填写", path, k)
						}
						t[k] = pv
						continue
					}
				}
				// 唯一能发现「库里的原值丢了 / 前端把占位符用在了新元素上」的信号。
				if IsCredentialField(k) {
					logger.L().Warn("敏感字段占位未匹配到原值，已置空", zap.String("path", path+"."+k))
				}
				t[k] = ""
				continue
			}
			// 拼接残留兜底：敏感字段值含 Mask 但非精确相等 → 拒绝保存。
			if s, ok := val.(string); ok && s != "" && IsCredentialField(k) && strings.Contains(s, Mask) {
				return nil, fmt.Errorf("敏感字段「%s.%s」含占位符 %s，疑似前端拼接，请重新填写", path, k, Mask)
			}
			var pv any
			if pm != nil {
				pv = pm[k]
			}
			v2, err := RestoreSensitive(val, pv, path+"."+k)
			if err != nil {
				return nil, err
			}
			t[k] = v2
		}
		return t, nil
	case []any:
		pl, _ := prev.([]any)
		byID := alignByID(pl)
		for i, val := range t {
			var pv any
			if byID != nil {
				if id, ok := elemID(val); ok {
					pv = byID[id]
				}
			} else if pl != nil && i < len(pl) {
				pv = pl[i]
			}
			v2, err := RestoreSensitive(val, pv, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			t[i] = v2
		}
		return t, nil
	default:
		return next, nil
	}
}

// ClearMaskLiterals 清理历史被误写入库的脱敏占位符（幂等）。
// 返回清理后的值、被清理的字段路径；占位符不可能是真实密钥，清空后由管理员重填。
func ClearMaskLiterals(key string, raw json.RawMessage) (json.RawMessage, []string, error) {
	if len(raw) == 0 {
		return raw, nil, nil
	}
	s, ok := scopeOf(key)
	if !ok {
		return raw, nil, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw, nil, err
	}
	if err := s.checkShape(v); err != nil {
		return raw, nil, err
	}
	var paths []string
	changed := false
	for _, t := range secretTargets(s, v) {
		for k, val := range t.obj {
			if !IsCredentialField(k) {
				continue
			}
			if str, ok := val.(string); ok && str == Mask {
				t.obj[k] = ""
				changed = true
				paths = append(paths, t.label+"."+k)
			}
		}
	}
	if !changed {
		return raw, nil, nil
	}
	sort.Strings(paths)
	out, err := json.Marshal(v)
	if err != nil {
		return raw, paths, err
	}
	return out, paths, nil
}

// RestoreDraft 还原“先测后存”草稿中的占位符（与保存同口径，不落库）。
func RestoreDraft(key string, draft, currentPlain json.RawMessage) (json.RawMessage, error) {
	if _, ok := scopeOf(key); !ok {
		return nil, fmt.Errorf("%s 不是含凭据的配置键", key)
	}
	if len(draft) == 0 {
		return draft, nil
	}
	decode := func(raw []byte) (any, error) {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		return v, nil
	}
	nextV, err := decode(draft)
	if err != nil {
		return nil, fmt.Errorf("草稿格式不合法: %w", err)
	}
	var prevV any
	if len(currentPlain) > 0 {
		prevV, err = decode(currentPlain)
		if err != nil {
			return nil, fmt.Errorf("当前配置格式不合法: %w", err)
		}
	}
	restored, err := RestoreSensitive(nextV, prevV, key)
	if err != nil {
		return nil, err
	}
	return json.Marshal(restored)
}

// alignByID 为「全部元素都有唯一非空字符串 id」的数组建立 id→元素索引。
func alignByID(items []any) map[string]any {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]any, len(items))
	for _, it := range items {
		id, ok := elemID(it)
		if !ok {
			return nil
		}
		if _, dup := out[id]; dup {
			return nil
		}
		out[id] = it
	}
	return out
}

// elemID 取元素的字符串 id（数字 id 或缺失都返回 false）。
func elemID(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	s, ok := m["id"].(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", false
	}
	return s, true
}
