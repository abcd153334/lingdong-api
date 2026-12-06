package apicontract

// 本文件是全部端点的**第二层契约**：参数、返回字段、错误码、示例、试运行风险。
//
// 与 catalog.go 的分工，不是按"重要性"分的，是按**审查强度**分的：
//
//	catalog.go  —— 权限边界（谁能调）。改错是越权。必须一眼扫完。
//	detail.go   —— 交互契约（怎么调）。改错是文档难看。字段多、体量大。
//
// 两处用 Key 关联。Key 打错字不会报错，只会让参数表静默变空（页面看起来
// 完全正常，只是"没有参数"），由 detail_gate_test.go 的 TestNoOrphanDetail
// 双向差集封死。
//
// 填充顺序按**分组**（同组端点参数高度同构，review 时一次核对一个 controller 域）：
//
//	批次 A  认证 6 + 账号 3 + 安全 10 = 19
//	批次 B  密钥 7 + 用量 4        = 11
//	批次 C  账单 5 + 任务 4 + 文件 2 = 11
//
// 每批写之前，先把该组 controller 里**三条通路**各查一次：
//  1. handler 内的 `c.Query(...)` / `c.Param(...)`
//  2. 跨包 helper（如 `relay.parseUsageFilter`、`controller.optionalUintQuery`）
//  3. `ShouldBindJSON` 的结构体字段
//
// 只查第一条必漏：`files.list` 的 key_id 藏在 portal_file.go 的 optionalUintQuery
// 里，跟同函数的 type/status 不是同一种写法。
//
// 另一个必须防的坑：**文档写的"必填"要与服务端真实校验一致**。
// `billing.orders_create` 的 client_order_no 在代码里空串是合法的
// （validClientOrderNo("") == true），若按业务愿望写成"必填"，
// 接入方会以为不传就 400，实际不传会每次多建一笔订单 —— 比 400 危险得多。

// details 是 Key -> 第二层契约。

var details = mergeDetails(
	detailAuthAccount,
	detailApps,
	detailSecurityKeys,
	detailUsageBilling,
	detailTasksFilesStorage,
)

// mergeDetails 把按端点域拆分的多张表合并成唯一索引。
//
// 重复 Key 不在这里 panic：重复声明属于开发期错误，由 detail_gate_test.go 的
// TestNoDuplicateDetailKeys 抓（与 rule.go 对 catalog 的处理保持一致）。
func mergeDetails(groups ...map[string]Detail) map[string]Detail {
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	out := make(map[string]Detail, total)
	for _, g := range groups {
		for k, v := range g {
			out[k] = v
		}
	}
	return out
}
