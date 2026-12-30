package canvasapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 本文件守住权重安装的边界：目录按平台过滤、下载链逐跳校验、落盘必须 size + sha256 通过。
// 下载链用预置响应替身驱动（不触网），文件层落临时目录。

// 内嵌目录必须能解析，且按平台过滤后只剩该平台真实可用的资产。
func TestLocalModelCatalogFiltersPlatform(t *testing.T) {
	all, err := localModelCatalog()
	if err != nil {
		t.Fatalf("内嵌目录应能解析：%v", err)
	}
	if len(all) == 0 {
		t.Fatal("目录不应为空")
	}
	for _, asset := range all {
		if !isPlainFileName(asset.FileName) {
			t.Fatalf("%s 的文件名不是纯文件名：%q", asset.ID, asset.FileName)
		}
		if asset.Size <= 0 || len(asset.SHA256) != 64 {
			t.Fatalf("%s 的 size/sha256 不完整", asset.ID)
		}
		if len(asset.Sources) == 0 {
			t.Fatalf("%s 没有下载源", asset.ID)
		}
		for _, source := range asset.Sources {
			if !strings.HasPrefix(source.URL, "https://") {
				t.Fatalf("%s 的源 %s 不是 HTTPS：%q", asset.ID, source.ID, source.URL)
			}
		}
	}

	linux := map[string]localModelAsset{}
	for _, asset := range localModelAssetsFor("linux-x64") {
		linux[asset.ID] = asset
	}
	if got := linux["deepFilterNet"].FileName; got != "deep-filter-0.5.6-x86_64-unknown-linux-musl" {
		t.Fatalf("linux 应取 linux 构建的降噪运行库，得到 %q", got)
	}
	for _, id := range []string{"senseVoice", "senseVoiceTokens", "sherpaAsr", "sherpaAsrDecoder", "sherpaAsrJoiner", "sherpaAsrTokens"} {
		if _, ok := linux[id]; ok {
			t.Fatalf("%s 只有 Windows 构建，不应出现在 linux-x64", id)
		}
	}
	if _, ok := linux["realEsrgan"]; !ok {
		t.Fatal("全平台通用资产应保留")
	}

	windows := map[string]localModelAsset{}
	for _, asset := range localModelAssetsFor("win32-x64") {
		windows[asset.ID] = asset
	}
	if got := windows["deepFilterNet"].FileName; got != "deep-filter-0.5.6-x86_64-pc-windows-msvc.exe" {
		t.Fatalf("win32 应取 Windows 构建的降噪运行库，得到 %q", got)
	}
	if _, ok := windows["senseVoice"]; !ok {
		t.Fatal("SenseVoice 模型应出现在 win32-x64")
	}
	if _, ok := windows["senseVoiceTokens"]; !ok {
		t.Fatal("SenseVoice 词表应出现在 win32-x64")
	}
}

// 三种情况都不可安装：依赖在当前平台缺构建、服务端执行器不调用、目录里没有。
func TestFindInstallableAsset(t *testing.T) {
	for _, tc := range []struct{ platform, id, why string }{
		{"linux-x64", "senseVoice", "只有 Windows 构建"},
		{"linux-x64", "sherpaAsr", "只有 Windows 构建"},
		{"win32-x64", "senseVoice", "服务端执行器不提供离线转写"},
		{"win32-x64", "sherpaAsr", "服务端执行器不提供流式语音输入"},
		{"linux-x64", "xfeat", "服务端执行器没有对齐操作"},
		{"linux-x64", "depthAnything", "服务端执行器没有深度操作"},
		{"linux-x64", "ppOcrV5Rec", "服务端执行器不调用图片 OCR"},
		{"linux-x64", "realEsrgan", "服务端执行器不调用图片超分"},
		{"linux-x64", "not-a-model", "目录外的模型"},
	} {
		if _, err := findInstallableAsset(tc.platform, tc.id); !errors.Is(err, errLocalModelUnknown) {
			t.Fatalf("%s（%s）不应可安装，得到 %v", tc.id, tc.why, err)
		}
	}
}

// 管理台清单与安装接口必须同源：清单里有的都能装，不能装的也不该出现在清单里。
func TestInstallableLocalModelAssets(t *testing.T) {
	linux := map[string]bool{}
	for _, asset := range installableLocalModelAssets("linux-x64") {
		if !asset.ServerRunnable {
			t.Fatalf("清单只应包含服务端执行器会调用的资产：%s", asset.ID)
		}
		linux[asset.ID] = true
	}
	for _, id := range []string{"sileroVad", "teed", "animeFace", "palmDetection", "handPose"} {
		if !linux[id] {
			t.Fatalf("linux 清单应包含服务端可执行资产 %s", id)
		}
	}
	for _, id := range []string{"senseVoice", "senseVoiceTokens", "sherpaAsr", "xfeat", "depthAnything", "realEsrgan", "ppOcrV5Rec", "ppOcrV5Det"} {
		if linux[id] {
			t.Fatalf("linux 清单不应包含服务端执行器不调用的 %s", id)
		}
	}
}

func TestAllowedDownloadHop(t *testing.T) {
	origin, err := url.Parse("https://hf-mirror.net/a/resolve/main/x.onnx")
	if err != nil {
		t.Fatalf("起始源应能解析：%v", err)
	}
	cases := []struct {
		name, sourceID, target string
		want                   bool
	}{
		{"起始源本身", "hfMirrorNet", "https://hf-mirror.net/a/resolve/main/x.onnx", true},
		{"同源其它路径", "hfMirrorNet", "https://hf-mirror.net/other", true},
		{"明文 HTTP", "hfMirrorNet", "http://hf-mirror.net/x", false},
		{"带凭据", "hfMirrorNet", "https://user:pw@hf-mirror.net/x", false},
		{"显式端口", "hfMirrorNet", "https://hf-mirror.net:443/x", false},
		{"模型站 CDN", "hfMirrorNet", "https://cdn-lfs.hf.co/x", true},
		{"模型站主域", "huggingface", "https://huggingface.co/x", true},
		{"模型站子域", "sufy", "https://cas-bridge.xethub.hf.co/x", true},
		{"模型站跳转去 GitHub", "hfMirrorNet", "https://github.com/x", false},
		{"GitHub 发布资源", "github", "https://release-assets.githubusercontent.com/x", true},
		{"GitHub 代理跳回官方", "ghfast", "https://raw.githubusercontent.com/x", true},
		{"GitHub 源跳去模型站", "github", "https://huggingface.co/x", false},
		{"魔搭 CDN", "modelScope", "https://cdn-lfs-cn-1.modelscope.cn/x", true},
		{"魔搭伪域名", "modelScope", "https://cdn-lfs-cn-1.modelscope.cn.evil.com/x", false},
		{"魔搭跳去别处", "modelScope", "https://www.modelscope.cn/x", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target, err := url.Parse(tc.target)
			if err != nil {
				t.Fatalf("目标应能解析：%v", err)
			}
			if got := allowedDownloadHop(tc.sourceID, origin, target); got != tc.want {
				t.Fatalf("allowedDownloadHop(%q, %q) = %v，应为 %v", tc.sourceID, tc.target, got, tc.want)
			}
		})
	}
}

// stubTransport 按 URL 返回预置响应并记录请求（不触网）；每次请求都重新构造响应体，
// 因为真实链路每次都是新连接，替身不能复用已经读完的 reader。
type stubTransport struct {
	replies   map[string]func() *http.Response
	requested []string
}

func (s *stubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	address := req.URL.String()
	s.requested = append(s.requested, address)
	build, ok := s.replies[address]
	if !ok {
		return nil, errors.New("stub: 未预置的地址 " + address)
	}
	return build(), nil
}

func stubResponse(status int, body []byte, headers map[string]string) func() *http.Response {
	return func() *http.Response {
		header := http.Header{}
		for key, value := range headers {
			header.Set(key, value)
		}
		return &http.Response{
			StatusCode:    status,
			Header:        header,
			Body:          io.NopCloser(bytes.NewReader(body)),
			ContentLength: int64(len(body)),
		}
	}
}

func TestOpenAssetStream(t *testing.T) {
	asset := localModelAsset{ID: "demo", FileName: "demo.onnx", Size: 4, SHA256: strings.Repeat("0", 64)}
	const start = "https://hf-mirror.net/demo.onnx"
	source := localModelSource{ID: "hfMirrorNet", URL: start}

	t.Run("直连成功", func(t *testing.T) {
		transport := &stubTransport{replies: map[string]func() *http.Response{
			start: stubResponse(http.StatusOK, []byte("data"), nil),
		}}
		client := localModelHTTPClient()
		client.Transport = transport
		body, err := openAssetStream(context.Background(), client, asset, source)
		if err != nil {
			t.Fatalf("合法源应能打开：%v", err)
		}
		defer body.Close()
		got, _ := io.ReadAll(body)
		if string(got) != "data" {
			t.Fatalf("应读到响应体，得到 %q", got)
		}
	})

	t.Run("跳转去受信任 CDN", func(t *testing.T) {
		const cdn = "https://cdn-lfs.hf.co/demo.onnx"
		transport := &stubTransport{replies: map[string]func() *http.Response{
			start: stubResponse(http.StatusFound, nil, map[string]string{"Location": cdn}),
			cdn:   stubResponse(http.StatusOK, []byte("data"), nil),
		}}
		client := localModelHTTPClient()
		client.Transport = transport
		body, err := openAssetStream(context.Background(), client, asset, source)
		if err != nil {
			t.Fatalf("跳转到模型站自己的 CDN 应放行：%v", err)
		}
		body.Close()
		if len(transport.requested) != 2 || transport.requested[1] != cdn {
			t.Fatalf("应逐跳请求并落到 CDN，实际 %v", transport.requested)
		}
	})

	t.Run("跳转越界", func(t *testing.T) {
		transport := &stubTransport{replies: map[string]func() *http.Response{
			start: stubResponse(http.StatusFound, nil, map[string]string{"Location": "https://evil.example.com/demo.onnx"}),
		}}
		client := localModelHTTPClient()
		client.Transport = transport
		if _, err := openAssetStream(context.Background(), client, asset, source); !errors.Is(err, errLocalModelDownload) {
			t.Fatalf("跳去白名单外的域名必须拒绝，得到 %v", err)
		}
		if len(transport.requested) != 1 {
			t.Fatalf("越界跳转不应被请求，实际 %v", transport.requested)
		}
	})

	t.Run("跳转次数超限", func(t *testing.T) {
		replies := map[string]func() *http.Response{}
		for hop := 0; hop <= localModelMaxRedirects; hop++ {
			from := start + "?hop=" + string(rune('a'+hop))
			to := start + "?hop=" + string(rune('a'+hop+1))
			replies[from] = stubResponse(http.StatusFound, nil, map[string]string{"Location": to})
		}
		client := localModelHTTPClient()
		client.Transport = &stubTransport{replies: replies}
		if _, err := openAssetStream(context.Background(), client, asset, source); !errors.Is(err, errLocalModelDownload) {
			t.Fatalf("跳转超过上限必须拒绝，得到 %v", err)
		}
	})

	t.Run("非 2xx 与声明体积超限", func(t *testing.T) {
		for name, resp := range map[string]func() *http.Response{
			"404":    stubResponse(http.StatusNotFound, nil, nil),
			"体积超过目录": stubResponse(http.StatusOK, []byte("data!"), nil),
		} {
			client := localModelHTTPClient()
			client.Transport = &stubTransport{replies: map[string]func() *http.Response{start: resp}}
			if _, err := openAssetStream(context.Background(), client, asset, source); !errors.Is(err, errLocalModelDownload) {
				t.Fatalf("%s 必须拒绝，得到 %v", name, err)
			}
		}
	})

	t.Run("非 HTTPS 源不发起请求", func(t *testing.T) {
		transport := &stubTransport{replies: map[string]func() *http.Response{}}
		client := localModelHTTPClient()
		client.Transport = transport
		plain := localModelSource{ID: "hfMirrorNet", URL: "http://hf-mirror.net/demo.onnx"}
		if _, err := openAssetStream(context.Background(), client, asset, plain); !errors.Is(err, errLocalModelDownload) {
			t.Fatalf("明文源必须拒绝，得到 %v", err)
		}
		if len(transport.requested) != 0 {
			t.Fatalf("不合规的地址不应被请求，实际 %v", transport.requested)
		}
	})
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestWriteVerified(t *testing.T) {
	root := t.TempDir()
	payload := []byte("weights")
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])
	final := filepath.Join(root, "demo.onnx")

	if err := writeVerified(root, "demo.onnx", int64(len(payload)), digest, bytes.NewReader(payload), nil); err != nil {
		t.Fatalf("内容与目录一致应落盘：%v", err)
	}
	data, err := os.ReadFile(final)
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("落盘内容应与来源一致：%v / %q", err, data)
	}
	info, err := os.Stat(final)
	if err != nil {
		t.Fatalf("应能读到落盘文件：%v", err)
	}
	// 只断言「全局可读」这一实际要求：Windows 下 Go 的权限位只有只读/可写两种，无法精确表达 0644。
	if info.Mode().Perm()&0o444 != 0o444 {
		t.Fatalf("执行节点以另一个 uid 只读挂载，文件必须全局可读，得到 %v", info.Mode().Perm())
	}
	if entries, _ := os.ReadDir(root); len(entries) != 1 {
		t.Fatalf("卷上只应有最终文件，实际 %d 项", len(entries))
	}

	// 大小不符、摘要不符、来源比目录声明的更大：都必须拒，且不留文件。
	for name, tc := range map[string]struct {
		size int64
		sha  string
		body []byte
	}{
		"大小不符":   {int64(len(payload)) + 1, digest, payload},
		"摘要不符":   {int64(len(payload)), strings.Repeat("0", 64), payload},
		"超出目录体积": {int64(len(payload)) - 1, digest, payload},
	} {
		err := writeVerified(root, "bad.onnx", tc.size, tc.sha, bytes.NewReader(tc.body), nil)
		if !errors.Is(err, errLocalModelVerify) {
			t.Fatalf("%s 应判为与目录不符，得到 %v", name, err)
		}
		if _, statErr := os.Stat(filepath.Join(root, "bad.onnx")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("%s 时不应留下文件", name)
		}
	}

	// 读流失败原样透传：上传端据此识别 413，下载端据此换源。
	tooLarge := &http.MaxBytesError{Limit: 1}
	err = writeVerified(root, "bad.onnx", 1, digest, io.MultiReader(strings.NewReader("x"), errReader{tooLarge}), nil)
	var maxBytes *http.MaxBytesError
	if !errors.As(err, &maxBytes) {
		t.Fatalf("读流错误应可被 errors.As 识别，得到 %v", err)
	}

	// 权重卷不可写：落盘失败归为存储问题（换源没有意义）。
	if err := writeVerified(final, "x.onnx", 1, digest, strings.NewReader("x"), nil); !errors.Is(err, errLocalModelStorage) {
		t.Fatalf("卷不可写应判为存储失败，得到 %v", err)
	}
}

// 进度回调首尾各一次，并收尾于总量（节流只影响中间频率，不影响首尾）。
func TestWriteVerifiedProgress(t *testing.T) {
	root := t.TempDir()
	payload := bytes.Repeat([]byte("weights"), 1024)
	sum := sha256.Sum256(payload)
	var seen []int64
	if err := writeVerified(root, "demo.onnx", int64(len(payload)), hex.EncodeToString(sum[:]),
		bytes.NewReader(payload), func(received int64) { seen = append(seen, received) }); err != nil {
		t.Fatalf("内容与目录一致应落盘：%v", err)
	}
	if len(seen) < 2 {
		t.Fatalf("进度应首尾各回调一次，得到 %v", seen)
	}
	if seen[0] <= 0 || seen[len(seen)-1] != int64(len(payload)) {
		t.Fatalf("进度应从首次写入开始、收尾于总量，得到 %v", seen)
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] < seen[i-1] {
			t.Fatalf("进度不应回退，得到 %v", seen)
		}
	}
}

func TestInstallLocalModelAsset(t *testing.T) {
	payload := []byte("weights")
	sum := sha256.Sum256(payload)
	asset := localModelAsset{
		ID: "demo", FileName: "demo.onnx", Size: int64(len(payload)), SHA256: hex.EncodeToString(sum[:]),
		Sources: []localModelSource{
			{ID: "hfMirrorNet", URL: "https://hf-mirror.net/demo.onnx"},
			{ID: "huggingface", URL: "https://huggingface.co/demo.onnx"},
		},
	}
	const mirror, hub = "https://hf-mirror.net/demo.onnx", "https://huggingface.co/demo.onnx"
	transport := &stubTransport{replies: map[string]func() *http.Response{
		mirror: stubResponse(http.StatusInternalServerError, nil, nil),
		hub:    stubResponse(http.StatusOK, payload, nil),
	}}
	client := localModelHTTPClient()
	client.Transport = transport
	ctx := context.Background()

	// 第一个源失败时自动换源；阶段按 下载 → 校验 回报。
	root := t.TempDir()
	var phases []string
	used, err := installLocalModelAsset(ctx, client, root, asset, "", func(phase string) { phases = append(phases, phase) }, nil)
	if err != nil {
		t.Fatalf("有可用源时应安装成功：%v", err)
	}
	if used != "huggingface" {
		t.Fatalf("应命中第二个源，得到 %q", used)
	}
	if len(phases) < 2 || phases[0] != localModelPhaseDownloading || phases[len(phases)-1] != localModelPhaseVerifying {
		t.Fatalf("阶段应从下载进入校验，得到 %v", phases)
	}

	// 已有且校验通过：幂等，不再下载。
	transport.requested = nil
	used, err = installLocalModelAsset(ctx, client, root, asset, "", nil, nil)
	if err != nil || used != "" || len(transport.requested) != 0 {
		t.Fatalf("已校验通过的文件应直接复用：used=%q requested=%v err=%v", used, transport.requested, err)
	}

	// 损坏重装：同体积但内容不符时必须重新下载并覆盖。
	if err := os.WriteFile(filepath.Join(root, asset.FileName), []byte("badbad!"), 0o644); err != nil {
		t.Fatalf("应能写入损坏文件：%v", err)
	}
	used, err = installLocalModelAsset(ctx, client, root, asset, "", nil, nil)
	if err != nil || used != "huggingface" {
		t.Fatalf("损坏文件应触发重装：used=%q err=%v", used, err)
	}
	data, _ := os.ReadFile(filepath.Join(root, asset.FileName))
	if !bytes.Equal(data, payload) {
		t.Fatalf("重装后内容应恢复，得到 %q", data)
	}

	// 非白名单源：目录里没有的源 id 直接拒绝，不发起任何请求。
	transport.requested = nil
	if _, err := installLocalModelAsset(ctx, client, root, asset, "evil", nil, nil); !errors.Is(err, errLocalModelSourceUnknown) {
		t.Fatalf("目录外的源 id 必须拒绝，得到 %v", err)
	}
	if len(transport.requested) != 0 {
		t.Fatalf("拒绝时不应发起请求，实际 %v", transport.requested)
	}

	// 所有源都失败（含摘要不符）：报下载失败，卷上不留半成品。
	fresh := t.TempDir()
	transport.replies = map[string]func() *http.Response{mirror: stubResponse(http.StatusOK, []byte("tampered"), nil)}
	if _, err := installLocalModelAsset(ctx, client, fresh, asset, "hfMirrorNet", nil, nil); !errors.Is(err, errLocalModelDownload) {
		t.Fatalf("摘要不符的源应判为下载失败，得到 %v", err)
	}
	if entries, _ := os.ReadDir(fresh); len(entries) != 0 {
		t.Fatalf("失败安装不应在卷上留下文件，实际 %d 项", len(entries))
	}

	// 权重卷不可写：立刻失败，不换源（第二个源是可用的，问题在本地卷）。
	transport.replies = map[string]func() *http.Response{
		mirror: stubResponse(http.StatusInternalServerError, nil, nil),
		hub:    stubResponse(http.StatusOK, payload, nil),
	}
	blocked := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatalf("应能写入占位文件：%v", err)
	}
	if _, err := installLocalModelAsset(ctx, client, blocked, asset, "", nil, nil); !errors.Is(err, errLocalModelStorage) {
		t.Fatalf("卷不可写应判为存储失败，得到 %v", err)
	}
}

func TestLocalModelDependents(t *testing.T) {
	assets := []localModelAsset{
		{ID: "ppOcrV5Rec", Requires: []string{"ppOcrV5Det"}},
		{ID: "ppOcrV5Det"},
		{ID: "handPose", Requires: []string{"palmDetection"}},
	}
	installed := []string{"ppOcrV5Rec", "ppOcrV5Det", "handPose"}
	if got := localModelDependents("ppOcrV5Det", installed, assets); len(got) != 1 || got[0] != "ppOcrV5Rec" {
		t.Fatalf("ppOcrV5Det 仍被 ppOcrV5Rec 依赖，得到 %v", got)
	}
	if got := localModelDependents("handPose", installed, assets); len(got) != 0 {
		t.Fatalf("没有模型依赖 handPose，得到 %v", got)
	}
	if got := localModelDependents("ppOcrV5Det", []string{"ghost"}, assets); len(got) != 0 {
		t.Fatalf("目录里已不存在的模型不算依赖，得到 %v", got)
	}
}

// 安装顺序：缺失依赖在前、主模型在最后；已安装依赖（含停用）跳过；平台缺依赖直接拒绝。
func TestPlanLocalModelInstall(t *testing.T) {
	assets := []localModelAsset{
		{ID: "ppOcrV5Rec", Requires: []string{"ppOcrV5Det"}},
		{ID: "ppOcrV5Det"},
		{ID: "handPose", Requires: []string{"palmDetection"}},
		{ID: "palmDetection"},
		{ID: "orphan", Requires: []string{"missing"}},
	}
	ids := func(plan []localModelAsset) []string {
		out := make([]string, 0, len(plan))
		for _, asset := range plan {
			out = append(out, asset.ID)
		}
		return out
	}

	plan, err := planLocalModelInstall(assets, map[string]bool{}, "ppOcrV5Rec")
	if err != nil {
		t.Fatalf("依赖齐全应能排计划：%v", err)
	}
	if got := ids(plan); len(got) != 2 || got[0] != "ppOcrV5Det" || got[1] != "ppOcrV5Rec" {
		t.Fatalf("依赖应在前、主模型在最后，得到 %v", got)
	}

	// 已安装的依赖不再重装（停用与否都跳过，启停只有一个入口）。
	plan, err = planLocalModelInstall(assets, map[string]bool{"ppOcrV5Det": true}, "ppOcrV5Rec")
	if err != nil {
		t.Fatalf("依赖已安装应能排计划：%v", err)
	}
	if got := ids(plan); len(got) != 1 || got[0] != "ppOcrV5Rec" {
		t.Fatalf("已安装依赖应跳过，得到 %v", got)
	}

	// 主模型总是重装（重新校验并原子替换），即使记录里已安装。
	plan, err = planLocalModelInstall(assets, map[string]bool{"ppOcrV5Rec": true, "ppOcrV5Det": true}, "ppOcrV5Rec")
	if err != nil || len(plan) != 1 || plan[0].ID != "ppOcrV5Rec" {
		t.Fatalf("主模型应始终在计划里，得到 %v / %v", ids(plan), err)
	}

	if _, err := planLocalModelInstall(assets, map[string]bool{}, "orphan"); !errors.Is(err, errLocalModelUnknown) {
		t.Fatalf("平台缺依赖应拒绝，得到 %v", err)
	}
	if _, err := planLocalModelInstall(assets, map[string]bool{}, "not-a-model"); !errors.Is(err, errLocalModelUnknown) {
		t.Fatalf("目录外的模型应拒绝，得到 %v", err)
	}
}

// 临时文件：崩溃残留按时间清理，卸载按模型归属清理，都不动正在写入的文件。
func TestLocalModelTempCleanup(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, localModelTempPrefix("demo.onnx")+"stale.tmp")
	fresh := filepath.Join(root, localModelTempPrefix("demo.onnx")+"fresh.tmp")
	other := filepath.Join(root, localModelTempPrefix("other.onnx")+"stale.tmp")
	for _, path := range []string{stale, fresh, other} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatalf("应能写入临时文件：%v", err)
		}
	}
	old := time.Now().Add(-2 * localModelInstallStateTTL)
	for _, path := range []string{stale, other} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatalf("应能改 mtime：%v", err)
		}
	}

	cleanupStaleLocalModelTemps(root, localModelInstallStateTTL)
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("超龄残留应被清理")
	}
	if _, err := os.Stat(other); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("超龄残留应被清理（不限模型）")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("正在写入的临时文件不应被动：%v", err)
	}

	removeLocalModelTemps(root, "demo.onnx")
	if _, err := os.Stat(fresh); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("卸载应清掉该模型的临时文件")
	}
}

// 安装状态表：闭包键原子占用、释放、全局上限、失败保留与惰性清理。
func TestLocalModelInstallState(t *testing.T) {
	const appID = uint64(4242)
	begin := func(target string, ids ...string) error {
		return tryBeginLocalModelInstall(appID, target, ids)
	}

	if err := begin("main", "main", "dep"); err != nil {
		t.Fatalf("首个任务应能占用：%v", err)
	}
	// 闭包内任一模型被占 → 整体拒绝，且不留下半个占用。
	if err := begin("other", "dep", "free"); !errors.Is(err, errLocalModelInstalling) {
		t.Fatalf("闭包重叠应拒绝，得到 %v", err)
	}
	release, err := holdLocalModel(appID, "free")
	if err != nil {
		t.Fatalf("被拒绝的任务不应占用任何键：%v", err)
	}
	release()
	if _, err := holdLocalModel(appID, "dep"); !errors.Is(err, errLocalModelInstalling) {
		t.Fatalf("占用中的模型键应拒绝单键占用，得到 %v", err)
	}

	// 全局上限：第二个任务可以，第三个不行。
	if err := begin("second", "second"); err != nil {
		t.Fatalf("第二个任务应能占用：%v", err)
	}
	if err := begin("third", "third"); !errors.Is(err, errLocalModelInstalling) {
		t.Fatalf("超过全局上限应拒绝，得到 %v", err)
	}

	// 进度可读可改。
	mainKey := localModelInstallKey(appID, "main")
	updateLocalModelInstall(mainKey, func(state *localModelInstallState) {
		state.Total = 30
		state.Received = 10
		state.Current = "dep"
	})
	installs := localModelInstalls(appID)
	if len(installs) != 2 {
		t.Fatalf("应返回两条进行中的任务，得到 %d", len(installs))
	}
	var main localModelInstallState
	for _, item := range installs {
		if item.ModelID == "main" {
			main = item
		}
	}
	if main.Received != 10 || main.Total != 30 || main.Current != "dep" || len(main.ModelIDs) != 2 {
		t.Fatalf("进度应可读，得到 %+v", main)
	}

	// 失败：释放占用、保留原因；成功：条目消失。
	finishLocalModelInstall(mainKey, errors.New("下载失败"))
	if _, err := holdLocalModel(appID, "dep"); err != nil {
		t.Fatalf("失败后应释放闭包键：%v", err)
	}
	if got := localModelInstalls(appID); len(got) != 2 || got[0].Phase != localModelPhaseFailed || got[0].Error == "" {
		t.Fatalf("失败条目应保留原因，得到 %+v", got)
	}
	finishLocalModelInstall(localModelInstallKey(appID, "second"), nil)
	if got := localModelInstalls(appID); len(got) != 1 || got[0].ModelID != "main" {
		t.Fatalf("成功条目应消失，得到 %+v", got)
	}

	// 超保留期的失败条目在读取时惰性清理。
	installStateMu.Lock()
	installStates[mainKey].UpdatedAt = time.Now().Add(-2 * localModelInstallStateTTL)
	installStateMu.Unlock()
	if got := localModelInstalls(appID); len(got) != 0 {
		t.Fatalf("超保留期的失败条目应被清理，得到 %+v", got)
	}
	if installTasks.Load() != 0 {
		t.Fatalf("全部结束后不应残留任务计数，得到 %d", installTasks.Load())
	}
}
