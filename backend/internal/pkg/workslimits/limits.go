// Package workslimits 是作品分享资产体积上限的**唯一真相源**。
//
// 两个消费者必须共用同一组数字，否则会出现「业务校验放行、请求体门先截断」
// 或反过来「请求体门放行、业务校验回 413」的分叉：
//   - apps/default/service：写入校验与 works/meta 下发；
//   - internal/middleware.BodyLimit：按路径给的请求体外层上限。
package workslimits

const (
	// CoverBytes：封面。列表一屏最多 48 张，5MB 兼顾画质与首屏。
	CoverBytes int64 = 5 << 20
	// VideoBytes：演示视频。
	VideoBytes int64 = 500 << 20
	// ProjectBytes：项目包（ZIP）。
	ProjectBytes int64 = 512 << 20
)
