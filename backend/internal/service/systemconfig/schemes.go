package systemconfig

import (
	"context"
	"sort"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/groupcfg"
	"lingdong-api/internal/service/storage"
)

// channelField 是渠道专属参数 schema 的一项：[键, 标签, 是否必填]。
type channelField = [3]string

// storageSchemes 是云存储的字段 schema（运行期真正读哪些字段，这里就必须列全）。
//
// s3/minio 的 region 与 path_style 以前只在 s3.go 里被读、schema 里没有 ⇒
// 运营改不了、校验看不见，只能手工改库。cos 的 endpoint 同理
// （私有化 / 加速域名的逃生口）。
var storageSchemes = map[string][]channelField{
	"s3": {
		{"endpoint", "Endpoint", "1"}, {"bucket", "Bucket", "1"},
		{"access_key", "Access Key", "1"}, {"secret_key", "Secret Key", "1"},
		{"region", "地域（默认 us-east-1）", "0"}, {"path_style", "Path Style（true 走路径寻址）", "0"},
	},
	"oss": {
		{"endpoint", "Endpoint（如 oss-cn-hangzhou.aliyuncs.com）", "1"}, {"bucket", "Bucket", "1"},
		{"access_key_id", "AccessKey ID", "1"}, {"access_key_secret", "AccessKey Secret", "1"},
	},
	"cos": {
		{"region", "地域（如 ap-guangzhou）", "1"}, {"bucket", "Bucket（name-appid）", "1"},
		{"secret_id", "SecretId", "1"}, {"secret_key", "SecretKey", "1"},
		{"endpoint", "访问域名（可选，私有化/加速域名）", "0"},
	},
	"minio": {
		{"endpoint", "Endpoint", "1"}, {"bucket", "Bucket", "1"},
		{"access_key", "Access Key", "1"}, {"secret_key", "Secret Key", "1"},
		{"region", "地域（默认 us-east-1）", "0"}, {"path_style", "Path Style（true 走路径寻址）", "0"},
	},
	"none": {},
}

// OrphanGroups 返回「有账号挂在上面、但分组折扣表里没有」的分组名（升序）。
//
// 这类分组会静默按 1.0（不打折）计费：计价不报错、账单也不会少，
// 只是运营以为「我给 vip 配了九折」，而那批账号从来没吃上。
// 把它顶在分组折扣表单上方，比事后对账便宜得多。
//
// 判据只看 users.group：分组是**账号**属性，密钥上不接受该字段 ——
// 能自填分组等于能给自己打折、能进专属渠道池。
func OrphanGroups(ctx context.Context, gdb *gorm.DB) []string {
	if gdb == nil {
		return nil
	}
	known := make(map[string]bool)
	for name := range groupcfg.Rules() {
		known[name] = true
	}
	var groups []string
	// group 是 PostgreSQL 保留字：不加引号的 `group <> ''` 会直接 42601，
	// 而这里又吞掉了 err（返回 nil），表现为「孤儿分组提示永远不出现」。
	if err := gdb.WithContext(ctx).Model(&model.User{}).
		Distinct().Where("\"group\" <> ''").Pluck("group", &groups).Error; err != nil {
		return nil
	}
	out := make([]string, 0, len(groups))
	for _, g := range groups {
		if !known[g] {
			out = append(out, g)
		}
	}
	sort.Strings(out)
	return out
}

// StorageScheme 是配置页渲染云存储渠道表单所需的 schema。
//
// Fields 每项四元组：[键, 标签, 是否必填("1"/"0"), 是否敏感("1"/"0")]。
// 敏感位由 storage.IsCredentialField 派生，前端据此渲染密码框——前端不再
// 自建「哪些字段是密文」的清单（第二真相源），只信后端下发。
type StorageScheme struct {
	ID     string      `json:"id"`
	Name   string      `json:"name"`
	Fields [][4]string `json:"fields"`
}

// storageSchemeOrder 是配置页的展示顺序（本地磁盘在最前：它是默认值）。
var storageSchemeOrder = []string{"none", "s3", "minio", "oss", "cos"}

// StorageSchemes 返回云存储渠道 schema（唯一真相源 = storageSchemes）。
//
// 供管理台配置页渲染表单。前端自带一份渠道字段列表的后果是必然漂移，
// 而漂移的表现是「后端支持的字段在前端填不了」（例如 COS 的私有化域名）。
func StorageSchemes() []StorageScheme {
	out := make([]StorageScheme, 0, len(storageSchemeOrder))
	for _, id := range storageSchemeOrder {
		fields, ok := storageSchemes[id]
		if !ok {
			continue
		}
		f := make([][4]string, len(fields))
		for i, ff := range fields {
			f[i] = [4]string{ff[0], ff[1], ff[2], bool01(storage.IsCredentialField(ff[0]))}
		}
		out = append(out, StorageScheme{ID: id, Name: SchemeLabel(id), Fields: f})
	}
	return out
}

// bool01 把 bool 转成 "1"/"0"（与 channelField 的必填位形态一致）。
func bool01(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// SchemeLabel 返回渠道的中文名（错误文案用；未知值回落原值）。
func SchemeLabel(scheme string) string {
	switch scheme {
	case "none", "":
		return "本地磁盘"
	case "s3":
		return "S3 兼容"
	case "minio":
		return "MinIO"
	case "oss":
		return "阿里云 OSS"
	case "cos":
		return "腾讯云 COS"
	}
	return scheme
}

var smsSchemes = map[string][]channelField{
	"aliyun":  {{"access_key_id", "AccessKey ID", "1"}, {"access_key_secret", "AccessKey Secret", "1"}, {"sign_name", "短信签名", "1"}, {"template_code", "模板 CODE", "1"}},
	"tencent": {{"secret_id", "SecretId", "1"}, {"secret_key", "SecretKey", "1"}, {"sdk_app_id", "SDK App ID", "1"}, {"sign_name", "短信签名", "1"}, {"template_id", "模板 ID", "1"}},
}

// SmsScheme 是配置页渲染短信渠道表单所需的 schema，形态与 StorageScheme 一致
// （Fields 四元组末位是敏感位，由 storage.IsCredentialField 派生）。
type SmsScheme struct {
	ID     string      `json:"id"`
	Name   string      `json:"name"`
	Fields [][4]string `json:"fields"`
}

// SmsChannelFieldKeys 返回某短信渠道的字段键列表（发送侧就绪判定共用同一份清单）。
func SmsChannelFieldKeys(id string) []string {
	fields, ok := smsSchemes[id]
	if !ok {
		return nil
	}
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		out = append(out, f[0])
	}
	return out
}

// SmsSchemes 返回短信渠道 schema（唯一真相源 = smsSchemes）。
//
// 与 StorageSchemes 同理：前端不维护第二份短信字段列表，只信后端下发。
func SmsSchemes() []SmsScheme {
	ids := []string{"aliyun", "tencent"}
	out := make([]SmsScheme, 0, len(ids))
	for _, id := range ids {
		fields, ok := smsSchemes[id]
		if !ok {
			continue
		}
		f := make([][4]string, len(fields))
		for i, ff := range fields {
			f[i] = [4]string{ff[0], ff[1], ff[2], bool01(storage.IsCredentialField(ff[0]))}
		}
		out = append(out, SmsScheme{ID: id, Name: smsSchemeLabel(id), Fields: f})
	}
	return out
}

// smsSchemeLabel 返回短信渠道中文名（未知值回落原值）。
func smsSchemeLabel(scheme string) string {
	switch scheme {
	case "aliyun":
		return "阿里云短信"
	case "tencent":
		return "腾讯云短信"
	}
	return scheme
}

// checkChannelRequired 仅校验当前选中渠道的必填参数（级联保存语义）。
func checkChannelRequired(ch map[string]any, scheme []channelField, label string) error {
	for _, f := range scheme {
		if f[2] != "1" {
			continue
		}
		if v, ok := ch[f[0]].(string); !ok || strings.TrimSpace(v) == "" {
			return errs.InvalidParam.WithMessage(label + "「" + f[1] + "」未填写")
		}
	}
	return nil
}
