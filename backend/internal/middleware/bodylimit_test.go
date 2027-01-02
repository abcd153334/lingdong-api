package middleware

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/conf"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/pkg/workslimits"
)

// 本文件守住 P0-2：`/v1/*` 的请求体门必须由**上传配置**推导。
//
// 改造前门写死 25 MiB，而配置里的全局上限默认 50 MiB ——
// 结果是「运营配 50MB，API 侧只能收 25MB，门户却能收 50MB」，
// 超限还表现为没头没尾的读错误，而不是 413。

// readThroughBodyLimit 构造一个挂了 BodyLimit 的 gin 服务，把 body 读进内存
// 后返回（读取错误原样带回，供断言 MaxBytesError）。
func readThroughBodyLimit(t *testing.T, path, ctype string, body []byte) (int64, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(BodyLimit())
	// 用 NoRoute 挂读取逻辑：让测试能覆盖任意真实路径（/v1/images/edits 等），
	// 不必为每条路径注册路由（BodyLimit 只看路径前缀，与路由表无关）。
	var n int64
	var readErr error
	r.NoRoute(func(c *gin.Context) {
		var b bytes.Buffer
		_, readErr = io.Copy(&b, c.Request.Body)
		n = int64(b.Len())
	})
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	r.ServeHTTP(httptest.NewRecorder(), req)
	return n, readErr
}

// withUploadsConfig 临时替换 uploads 配置，并让请求体门缓存立即失效。
func withUploadsConfig(t *testing.T, limits map[string]int64) {
	t.Helper()
	prev := conf.System().All()
	t.Cleanup(func() {
		conf.System().Reload(prev)
		uploadcfg.ResetCapCache()
	})
	var s = uploadcfg.Defaults()
	s.Limits = limits
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("构造配置失败: %v", err)
	}
	conf.System().Set("uploads", raw)
	uploadcfg.ResetCapCache()
}

func TestBodyLimitRelayGateAdmitsMultipartRange(t *testing.T) {
	// 17 MiB multipart：旧实现（16 MiB 门）在这里就 MaxBytesError。
	body := make([]byte, (17<<20)+1)
	n, err := readThroughBodyLimit(t, "/v1/images/edits", "multipart/form-data; boundary=b", body)
	if err != nil {
		t.Fatalf("17 MiB multipart 应通过 /v1 门到达 handler：%v", err)
	}
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		t.Fatal("不应出现 MaxBytesError：门必须 ≥ 配置推导出的上限")
	}
	if n != int64(len(body)) {
		t.Fatalf("body 应完整：读 %d / 发 %d", n, len(body))
	}
}

// TestBodyLimitWorksAssetsUseSharedCaps 守住作品分享上传：
// 这三条原始流 PUT 曾被默认 1 MiB 门截断（压缩包一上传就 500）。
// 上限必须与 works 业务常量同源，且按资产种类区分。
func TestBodyLimitWorksAssetsUseSharedCaps(t *testing.T) {
	// 50 MiB 项目包：旧实现被 1 MiB 门截断。
	project := make([]byte, (50<<20)+1)
	n, err := readThroughBodyLimit(
		t, "/api/apps/default/works/01ABC/assets/project", "application/zip", project,
	)
	if err != nil {
		t.Fatalf("50 MiB 项目包应通过请求体门：%v", err)
	}
	if n != int64(len(project)) {
		t.Fatalf("body 应完整：读 %d / 发 %d", n, len(project))
	}

	// 封面：超过共享上限必须被门截断（业务允许 5MB，6MB 应在更早的门口就失败）。
	cover := make([]byte, workslimits.CoverBytes+1)
	_, err = readThroughBodyLimit(
		t, "/api/apps/default/works/01ABC/assets/cover", "image/png", cover,
	)
	var mbe *http.MaxBytesError
	if !errors.As(err, &mbe) {
		t.Fatalf("超限封面应被门拦下（MaxBytesError），实际 err=%v", err)
	}
}

// TestBodyLimitFollowsUploadsConfig 是本次整改的核心断言：
// 门跟着配置走 —— 把视频类调到 3MB，5MB 的请求必须被拦、2MB 必须放过。
func TestBodyLimitFollowsUploadsConfig(t *testing.T) {
	withUploadsConfig(t, map[string]int64{
		uploadcfg.KindImage: 2, uploadcfg.KindAudio: 2, uploadcfg.KindVideo: 3,
		uploadcfg.KindDocument: 2, uploadcfg.KindText: 1,
	})

	small := make([]byte, 2<<20)
	if _, err := readThroughBodyLimit(t, "/v1/files", "multipart/form-data; boundary=b", small); err != nil {
		t.Fatalf("2 MiB 应放行（门 = 3MB + 1MB 开销）：%v", err)
	}

	big := make([]byte, 5<<20)
	_, err := readThroughBodyLimit(t, "/v1/files", "multipart/form-data; boundary=b", big)
	var mbe *http.MaxBytesError
	if !errors.As(err, &mbe) {
		t.Fatalf("5 MiB 应被门拦下（MaxBytesError），实际 err=%v", err)
	}
}

func TestBodyLimitPortalJSONUnchanged(t *testing.T) {
	// 门户 JSON 门 1 MiB 语义不变：2 MiB JSON 必须被拦。
	body := []byte(`{"pad":"` + strings.Repeat("x", 2<<20) + `"}`)
	_, err := readThroughBodyLimit(t, "/api/portal/other", "application/json", body)
	var mbe *http.MaxBytesError
	if !errors.As(err, &mbe) {
		t.Fatalf("门户 2 MiB JSON 应被 1 MiB 门拦下，实际 err=%v", err)
	}
}

// TestBodyLimitPathTiers 守住 C2：分档**按路径**，不看 Content-Type。
//
// 旧实现的判据是「路径不以 /v1/ 开头 **且** Content-Type 含 application/json」，
// 于是把 Content-Type 写成 text/plain 就能让未认证端点收到上传总上限（默认 201 MiB）。
// 现在默认 1 MiB，只有登记过的上传入口才放开。
func TestBodyLimitPathTiers(t *testing.T) {
	withUploadsConfig(t, map[string]int64{
		uploadcfg.KindImage: 2, uploadcfg.KindAudio: 2, uploadcfg.KindVideo: 3,
		uploadcfg.KindDocument: 2, uploadcfg.KindText: 1,
	})

	// 1) 非上传路径：不论 Content-Type 是什么，都只有 1 MiB。
	//    multipart 也要拦 —— 它同样不在登记表里。
	for _, ctype := range []string{"text/plain", "", "application/json", "multipart/form-data"} {
		big := make([]byte, 2<<20)
		_, err := readThroughBodyLimit(t, "/api/portal/other", ctype, big)
		var mbe *http.MaxBytesError
		if !errors.As(err, &mbe) {
			t.Fatalf("Content-Type=%q 时 2 MiB 应被 1 MiB 门拦下（旧实现只拦 JSON，改个头就绕过）", ctype)
		}
	}

	// 2) 登记过的上传入口：落到上传总上限（此配置下 = 3MB + 1MB 开销）。
	//    /v1beta 与 /suno 不以 /v1/ 开头，漏登记就会被 1 MiB 误杀。
	for _, path := range []string{
		"/v1/files",
		"/v1/images/edits",
		"/v1beta/models/gemini-2.0:generateContent",
		"/suno/submit/music",
		"/api/portal/files",
		"/api/user/chat/attachments",
		"/api/portal/me/avatar",
		"/api/admin/icons",
		"/api/admin/apps/1/content-assets",
		"/api/admin/apps/1/local-models/demucs/upload",
	} {
		small := make([]byte, 2<<20)
		if _, err := readThroughBodyLimit(t, path, "multipart/form-data", small); err != nil {
			t.Fatalf("%s 的 2 MiB 上传应放行：%v", path, err)
		}
	}

	// 3) 权重管理面的其余端点（列表 / 启停 / 安装 / 卸载）仍是 1 MiB：
	//    只放开上传这一条路径形状，不能把整组管理面端点一起放宽。
	for _, path := range []string{
		"/api/admin/apps/1/local-models",
		"/api/admin/apps/1/local-models/demucs",
		"/api/admin/apps/1/local-models/demucs/install",
	} {
		body := make([]byte, 2<<20)
		if _, err := readThroughBodyLimit(t, path, "application/json", body); err == nil {
			t.Fatalf("%s 不应放宽到上传档：只有 upload 入口登记过", path)
		}
	}
}

// TestBodyLimitCanvasTiers 守住画布与执行节点通道的档位登记：
// 生成类 JSON（白模预演 / 助手）与上传、内部通道必须放开，
// 画布其余 JSON 端点仍是 1 MiB（不能整组放宽）。
func TestBodyLimitCanvasTiers(t *testing.T) {
	withUploadsConfig(t, map[string]int64{
		uploadcfg.KindImage: 2, uploadcfg.KindAudio: 2, uploadcfg.KindVideo: 3,
		uploadcfg.KindDocument: 2, uploadcfg.KindText: 1,
	})

	// 1) 生成类 JSON：4 MiB 必须放行（引用化后仍可能带场景文档与工具结果）。
	for _, path := range []string{
		"/api/canvas/projects/p1/previz/run",
		"/api/canvas/projects/p1/previz/tool-result",
		"/api/canvas/projects/p1/previz/answer",
		"/api/canvas-desktop/projects/p1/previz/run",
		"/api/canvas/projects/p1/agent/run",
		"/api/canvas/projects/p1/agent/canvas-result",
	} {
		body := make([]byte, 4<<20)
		if _, err := readThroughBodyLimit(t, path, "application/json", body); err != nil {
			t.Fatalf("%s 的 4 MiB JSON 应放行：%v", path, err)
		}
	}

	// 2) 上传与内部通道：走上传总上限（此配置下 = 3MB + 1MB 开销）。
	for _, path := range []string{
		"/api/canvas/projects/p1/storage/files",
		"/api/canvas/media-library",
		"/api/canvas/editor/transcriptions",
		"/api/canvas-desktop/editor/transcriptions",
		"/internal/canvas/worker/projects/p1/files",
		"/internal/canvas/worker/projects/p1/artifacts",
	} {
		small := make([]byte, 2<<20)
		if _, err := readThroughBodyLimit(t, path, "multipart/form-data", small); err != nil {
			t.Fatalf("%s 的 2 MiB 应放行：%v", path, err)
		}
	}

	// 2.1) 项目不可变 blob 原始流上传：档位与 handler 同源（blobs.MaxBlobBytes），
	// 不能落回默认 1 MiB，否则 >1 MiB 的聊天附件/工作区文件会在业务校验前被截断。
	for _, path := range []string{
		"/api/canvas/projects/p1/blobs",
		"/api/canvas-desktop/projects/p1/blobs",
	} {
		body := make([]byte, 2<<20)
		if _, err := readThroughBodyLimit(t, path, "application/octet-stream", body); err != nil {
			t.Fatalf("%s 的 2 MiB 原始流应放行：%v", path, err)
		}
		if got := bodyLimitFor(path); got != blobs.MaxBlobBytes {
			t.Fatalf("%s 的请求体上限应为 blobs.MaxBlobBytes=%d，实际 %d", path, blobs.MaxBlobBytes, got)
		}
	}

	// 2.2) 执行节点对话网关与 relay chat 同源上限（64MiB）：4MiB 多模态历史必须放行，
	// 不能落回默认 1MiB 门（旧缺陷：大对话被截断后返回控制面 413，SDK 显示空响应）。
	for _, path := range []string{
		"/api/canvas-llm/v1/chat/completions",
		"/v1/chat/completions",
		"/v1/messages",
	} {
		if got := bodyLimitFor(path); got != MaxChatBodyBytes {
			t.Fatalf("%s 的请求体上限应为 MaxChatBodyBytes=%d，实际 %d", path, MaxChatBodyBytes, got)
		}
		body := make([]byte, 4<<20)
		if _, err := readThroughBodyLimit(t, path, "application/json", body); err != nil {
			t.Fatalf("%s 的 4 MiB JSON 应放行：%v", path, err)
		}
	}

	// 2.3) 画布音频/多模态对话（/chat）与 LLM 网关共用 64MiB：音频 base64 会超过 1MiB。
	for _, path := range []string{
		"/api/canvas/projects/p1/chat",
		"/api/canvas-desktop/projects/p1/chat",
	} {
		if got := bodyLimitFor(path); got != MaxChatBodyBytes {
			t.Fatalf("%s 的请求体上限应为 MaxChatBodyBytes=%d，实际 %d", path, MaxChatBodyBytes, got)
		}
		body := make([]byte, 4<<20)
		if _, err := readThroughBodyLimit(t, path, "application/json", body); err != nil {
			t.Fatalf("%s 的 4 MiB 音频 JSON 应放行：%v", path, err)
		}
	}

	// 3) 画布其余 JSON 端点仍是 1 MiB：2 MiB 必须被拦。
	for _, path := range []string{
		"/api/canvas/projects/p1/workspace/text",
		"/api/canvas/projects/p1/previz/host-context",
		"/api/canvas/projects",
	} {
		body := make([]byte, 2<<20)
		_, err := readThroughBodyLimit(t, path, "application/json", body)
		var mbe *http.MaxBytesError
		if !errors.As(err, &mbe) {
			t.Fatalf("%s 的 2 MiB JSON 应被 1 MiB 门拦下，实际 err=%v", path, err)
		}
	}
}
