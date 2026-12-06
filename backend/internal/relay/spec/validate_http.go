package spec

import (
	"errors"
	"fmt"
	"lingdong-api/internal/pkg/taskstate"
	"sort"
	"strings"
)

func errCodePath(e *ErrSpec) string {
	if e == nil {
		return ""
	}
	return e.CodePath
}

func errMsgPath(e *ErrSpec) string {
	if e == nil {
		return ""
	}
	return e.MessagePath
}

// validateUpstreamPath 校验上游相对路径。
//
// 复用 declarative.go 的同款规则（这里不 import relay 以免成环，规则逐条对齐）：
// 必须以 / 开头、不含协议与 ..、不含空白与控制字符、长度受限。
//
// vars 是**允许出现的占位符名集合**（保存期定源）：`upstream_model` 来自绑定，
// 其余来自本端点的 request_fields。运行期不做"猜来源"，避免同一份配置在两次调用
// 里取到不同的值。
func validateUpstreamPath(p string, poll bool, vars map[string]bool) error {
	p = strings.TrimSpace(p)
	if p == "" {
		return errors.New("path 不能为空")
	}
	if len(p) > MaxPathLen {
		return fmt.Errorf("path 超过 %d 字节", MaxPathLen)
	}
	if strings.Contains(p, "://") || strings.Contains(p, "..") {
		return errors.New("path 不能包含协议或 ..")
	}
	// % 会打开 %2e%2e / %2f 这类编码绕过，而占位符的值由我们 PathEscape 注入，
	// 静态路径段没有任何理由需要百分号。
	if strings.Contains(p, "%") {
		return errors.New("path 不能包含 %（请直接写字符，占位符值由平台编码）")
	}
	if !strings.HasPrefix(p, "/") {
		return errors.New("path 必须以 / 开头")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || r == ' ' {
			return errors.New("path 不能包含空白或控制字符")
		}
	}
	if !safePath.MatchString(p) {
		return errors.New("path 含有不允许的字符")
	}

	names := pathPlaceholders(p)
	if poll {
		// poll：唯一允许的占位符就是 {task_id}，且必须出现恰好一次
		if len(names) != 1 || names[0] != "task_id" {
			return errors.New("轮询端点的 path 必须包含且只包含一个 {task_id} 占位符")
		}
		return nil
	}
	if len(names) > MaxPathVars {
		return fmt.Errorf("path 占位符最多 %d 个", MaxPathVars)
	}
	seen := map[string]bool{}
	for _, n := range names {
		if n == "task_id" {
			return errors.New("只有轮询端点的 path 能使用 {task_id}")
		}
		if !vars[n] {
			return fmt.Errorf("占位符 {%s} 未声明（可用：upstream_model 或 request_fields 里的字段名）", n)
		}
		if seen[n] {
			return fmt.Errorf("占位符 {%s} 重复出现（同一个值只替换一次）", n)
		}
		seen[n] = true
	}
	return nil
}

// validateSelector 校验产物选择器。
func validateSelector(field string, sel *URLSelector) error {
	if sel == nil {
		return nil
	}
	if strings.TrimSpace(sel.Path) == "" {
		return fieldErr(field, "path 不能为空")
	}
	if err := validateJSONPath(sel.Path, field); err != nil {
		return err
	}
	if len(sel.Where) == 0 {
		return nil
	}
	// where 的语义是「数组元素里某个字段等于某值」，所以路径必须落到数组元素上。
	if !strings.Contains(sel.Path, "[*]") {
		return fieldErr(field+".where", "只有数组路径（$.a[*].b）才能用 where 过滤")
	}
	if len(sel.Where) > MaxSelectorWhere {
		return fieldErr(field+".where", fmt.Sprintf("过滤条件最多 %d 条", MaxSelectorWhere))
	}
	for k, v := range sel.Where {
		if strings.TrimSpace(k) == "" || strings.Count(k, ".") > 2 {
			return fieldErr(field+".where", fmt.Sprintf("过滤键 %q 不合法（元素内浅路径，最多两层）", k))
		}
		if len(v) > 64 {
			return fieldErr(field+".where."+k, "过滤值过长")
		}
	}
	return nil
}

func validateAuth(a Auth) error {
	in := strings.ToLower(strings.TrimSpace(a.In))
	switch in {
	case "", "header":
		name := strings.ToLower(strings.TrimSpace(a.Name))
		if name == "" {
			name = "authorization"
		}
		if !allowedAuthHeaders[name] {
			return fmt.Errorf("鉴权头 %q 不在允许清单内", a.Name)
		}
	case "query", "body":
		if !identRe.MatchString(strings.TrimSpace(a.Name)) {
			return errors.New("放在 query/body 里的鉴权字段名必须是合法标识符")
		}
	default:
		return errors.New("auth.in 只能是 header / query / body")
	}
	return nil
}

func validateBody(prefix string, b BodySpec) error {
	if len(b.Const) > MaxConstKeys {
		return fieldErr(prefix+".const", fmt.Sprintf("常量字段最多 %d 个", MaxConstKeys))
	}
	for k, v := range b.Const {
		if !identRe.MatchString(k) {
			return fieldErr(prefix+".const", fmt.Sprintf("字段名 %q 不合法", k))
		}
		if err := validateConstValue(k, v); err != nil {
			return fieldErr(prefix+".const."+k, err.Error())
		}
	}
	if len(b.Copy) > MaxCopyKeys {
		return fieldErr(prefix+".copy", fmt.Sprintf("复制字段最多 %d 个", MaxCopyKeys))
	}
	for k, v := range b.Copy {
		if !identRe.MatchString(k) {
			return fieldErr(prefix+".copy", fmt.Sprintf("目标字段名 %q 不合法", k))
		}
		if len(v) == 0 {
			return fieldErr(prefix+".copy."+k, "来源不能为空")
		}
		if len(v) > MaxCopyCandidates {
			return fieldErr(prefix+".copy."+k, fmt.Sprintf("候选来源最多 %d 个", MaxCopyCandidates))
		}
		for _, src := range v {
			if !reqRefRe.MatchString(src) {
				return fieldErr(prefix+".copy."+k, "来源必须是 $req.<字段>")
			}
		}
	}
	if len(b.Arrays) > MaxArrays {
		return fieldErr(prefix+".arrays", fmt.Sprintf("数组映射最多 %d 个", MaxArrays))
	}
	for k, arr := range b.Arrays {
		if !identRe.MatchString(k) {
			return fieldErr(prefix+".arrays", fmt.Sprintf("数组字段名 %q 不合法", k))
		}
		if !reqRefRe.MatchString(arr.From) {
			return fieldErr(prefix+".arrays."+k+".from", "来源必须是 $req.<字段>")
		}
		if arr.Max < 0 || arr.Max > MaxArrayItems {
			return fieldErr(prefix+".arrays."+k+".max", fmt.Sprintf("max 需在 0–%d 之间", MaxArrayItems))
		}
		if len(arr.Item) == 0 {
			return fieldErr(prefix+".arrays."+k+".item", "item 不能为空")
		}
		for ik, iv := range arr.Item {
			if !identRe.MatchString(ik) {
				return fieldErr(prefix+".arrays."+k+".item", fmt.Sprintf("元素字段名 %q 不合法", ik))
			}
			if iv != "$value" {
				return fieldErr(prefix+".arrays."+k+".item."+ik, "数组元素内只能使用 $value")
			}
		}
	}
	for _, f := range b.Drop {
		if !identRe.MatchString(f) {
			return fieldErr(prefix+".drop", fmt.Sprintf("字段名 %q 不合法", f))
		}
	}
	return nil
}

// statusMapRequired 是必须声明的两个终态。
//
// 只强制这两态：未知状态一律按 running 处理（见 adapter.poll），
// 所以排队/进行中的取值可以有遗漏（多轮询一次不会错账）；
// 而 succeeded / failed 是**收钱与否**的判定，缺一个就会把失败当成功、
// 或者把完成的任务永远挂着，必须由运营显式给出。
var statusMapRequired = []string{string(taskstate.Succeeded), string(taskstate.Failed)}

func validateStatusMap(prefix string, m map[string][]string) error {
	if len(m) == 0 {
		return fieldErr(prefix, "轮询端点必须声明 status_map（上游状态值 → 平台状态）")
	}
	allowed := map[string]bool{}
	for _, s := range StatusStates {
		allowed[s] = true
	}
	// 键排序后校验：map 遍历顺序随机，不排序的话同一条错配置每次给出不同的
	// 错误文案，用户会以为改过之后又冒出新问题。
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !allowed[k] {
			return fieldErr(prefix, fmt.Sprintf("status_map 的键 %q 不支持（只能是 %s）",
				k, strings.Join(StatusStates, "/")))
		}
	}
	for _, k := range statusMapRequired {
		if len(m[k]) == 0 {
			return fieldErr(prefix, fmt.Sprintf("status_map 缺少 %q 的取值（succeeded 与 failed 是终态判定，必须齐全）", k))
		}
	}
	seen := map[string]string{}
	for _, k := range keys {
		for _, v := range m[k] {
			v = strings.TrimSpace(v)
			if v == "" {
				return fieldErr(prefix, "status_map 里的状态值不能为空")
			}
			if prev, ok := seen[v]; ok && prev != k {
				return fieldErr(prefix, fmt.Sprintf("状态值 %q 同时映射到 %s 与 %s", v, prev, k))
			}
			seen[v] = k
		}
	}
	return nil
}

func validateJSONPath(p, field string) error {
	if !jsonPath.MatchString(p) {
		return fieldErr(field, "取值路径只支持 $.a.b / $.a[0].b / $.a[*].b 三种写法")
	}
	if strings.Count(p, ".")+strings.Count(p, "[") > MaxJSONPathDeep {
		return fieldErr(field, fmt.Sprintf("取值路径层级不得超过 %d 层", MaxJSONPathDeep))
	}
	return nil
}
