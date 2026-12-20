package adapters

import (
	"strings"

	"lingdong-api/internal/service/billing"
)

// nanoImageSizeOf 返回 Nano Banana 系列要下发的 image_size / imageSize（空 = 不下发）。
//
// 多米与 Grsai 的 Nano 协议共用同一套平台语义（单真相源，避免两份实现漂移）：
//   - 像素写法 → 原文透传；
//   - 档位写法 → 归一后的大写档位；
//   - 画幅写法（`16:9`）→ 不下发：它属于 aspect_ratio，塞进 image_size 是非法值；
//   - auto / 没写 → 不下发（image_size 没有 auto 取值）；
//   - 其余上游私有写法 → 原文透传，由上游判定。
func nanoImageSizeOf(im billing.ImageSize) string {
	switch im.Source {
	case billing.ImageSizeSourcePixels:
		return strings.TrimSpace(im.Raw)
	case billing.ImageSizeSourceTier:
		return strings.ToUpper(strings.TrimSpace(im.DeclaredTier))
	case billing.ImageSizeSourceRatio, billing.ImageSizeSourceAuto:
		// 画幅只进 aspect_ratio；auto 在 image_size 里没有取值。
		// 这里按 Source（唯一语义）分派，不再用 `Unknown == Ratio` 这种隐式不变量：
		// 一旦用户同时写了 size=16:9 与 aspect_ratio=4:3，Ratio 被后者覆盖，
		// 旧判据就会失效并把 "16:9" 塞进 image_size（上游直接 400）。
		return ""
	}
	// 其余（上游私有写法）：原文透传，由上游判定。
	return strings.TrimSpace(im.Raw)
}
