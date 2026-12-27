package upgrader

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lingdong-api/internal/service/releaseupdate"
)

// imageRef 是 `tag-release.sh --print-images` 输出的一个待准备镜像。
type imageRef struct {
	Service string
	Ref     string
	Repo    string
	Tag     string
}

func parseImageRefLine(line string) (imageRef, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return imageRef{}, false
	}
	svc, ref, ok := strings.Cut(line, "|")
	if !ok {
		return imageRef{}, false
	}
	svc = strings.TrimSpace(svc)
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return imageRef{}, false
	}
	repo := repoOf(ref)
	tag := "latest"
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		tag = ref[i+1:]
	}
	return imageRef{Service: svc, Ref: ref, Repo: repo, Tag: tag}, true
}

func parseImageList(out string) []imageRef {
	var list []imageRef
	seen := make(map[string]bool)
	for _, line := range strings.Split(out, "\n") {
		img, ok := parseImageRefLine(line)
		if !ok || seen[img.Ref] {
			continue
		}
		seen[img.Ref] = true
		list = append(list, img)
	}
	return list
}

// listImages 通过目标发布包内的 tag-release.sh 获取本次需要准备的镜像清单，
// 镜像仓库推导只保留在脚本一处，不在 Go 里复制 .env 规则。
func (a *agentPlatform) listImages(ctx context.Context, stagedDeploy, tag string) ([]imageRef, error) {
	script := filepath.Join(stagedDeploy, "scripts", "tag-release.sh")
	out, err := a.p.output(ctx, filepath.Dir(stagedDeploy), "bash", script, tag, "--print-images")
	if err != nil {
		return nil, err
	}
	images := parseImageList(out)
	if len(images) == 0 {
		return nil, fmt.Errorf("镜像清单为空")
	}
	return images, nil
}

func (a *agentPlatform) imagePresent(ctx context.Context, ref string) bool {
	_, err := a.p.output(ctx, "", "docker", "image", "inspect", ref)
	return err == nil
}

// dockerSocketPath 允许测试通过环境变量注入假 Docker API。
func dockerSocketPath() string {
	if v := strings.TrimSpace(os.Getenv("LD_DOCKER_SOCKET")); v != "" {
		return v
	}
	return "/var/run/docker.sock"
}

func dockerAPIClient() *http.Client {
	sock := dockerSocketPath()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", sock)
		},
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
	return &http.Client{Transport: tr}
}

// registryOf 从镜像引用中取 registry host（与 Docker 的规范化一致）。
func registryOf(ref string) string {
	first, _, hasSlash := strings.Cut(ref, "/")
	if !hasSlash {
		return "docker.io"
	}
	if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
		return first
	}
	return "docker.io"
}

// dockerRegistryAuth 尽力从 Docker 配置解析 registry 认证；失败返回空（按匿名拉取）。
// 不记录/不打印任何凭据；私有仓库认证不可用时调用方会回退原脚本路径。
func dockerRegistryAuth(registry string) string {
	cfgDir := strings.TrimSpace(os.Getenv("DOCKER_CONFIG"))
	if cfgDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			cfgDir = filepath.Join(home, ".docker")
		}
	}
	if cfgDir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
	if err != nil {
		return ""
	}
	var cfg struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
		CredsStore  string            `json:"credsStore"`
		CredHelpers map[string]string `json:"credHelpers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return ""
	}
	server := registry
	if registry == "docker.io" {
		server = "https://index.docker.io/v1/"
	}
	// credHelpers / credsStore 优先，其次 auths（标准 Docker 行为）。
	helper := cfg.CredHelpers[server]
	if helper == "" {
		helper = cfg.CredHelpers[registry]
	}
	if helper == "" {
		helper = cfg.CredsStore
	}
	if helper != "" {
		if user, pass, ok := credentialHelperGet(helper, server); ok {
			return encodeRegistryAuth(user, pass, server)
		}
	}
	if entry, ok := cfg.Auths[server]; ok && entry.Auth != "" {
		if dec, err := base64.StdEncoding.DecodeString(entry.Auth); err == nil {
			if user, pass, ok := strings.Cut(string(dec), ":"); ok {
				return encodeRegistryAuth(user, pass, server)
			}
		}
	}
	if entry, ok := cfg.Auths[registry]; ok && entry.Auth != "" {
		if dec, err := base64.StdEncoding.DecodeString(entry.Auth); err == nil {
			if user, pass, ok := strings.Cut(string(dec), ":"); ok {
				return encodeRegistryAuth(user, pass, server)
			}
		}
	}
	return ""
}

func credentialHelperGet(helper, server string) (string, string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker-credential-"+helper, "get")
	cmd.Stdin = strings.NewReader(server)
	out, err := cmd.Output()
	if err != nil {
		return "", "", false
	}
	var resp struct {
		Username string `json:"Username"`
		Secret   string `json:"Secret"`
	}
	if err := json.Unmarshal(out, &resp); err != nil || resp.Username == "" {
		return "", "", false
	}
	return resp.Username, resp.Secret, true
}

func encodeRegistryAuth(user, pass, server string) string {
	raw, err := json.Marshal(map[string]string{
		"username":      user,
		"password":      pass,
		"serveraddress": server,
	})
	if err != nil {
		return ""
	}
	return base64.URLEncoding.EncodeToString(raw)
}

type pullProgress struct {
	ID             string `json:"id"`
	Status         string `json:"status"`
	ProgressDetail struct {
		Current int64 `json:"current"`
		Total   int64 `json:"total"`
	} `json:"progressDetail"`
	Error string `json:"error"`
}

// pullImageStream 通过 Docker Engine API 拉取单个镜像并流式解析 layer 进度。
// 返回的 raw 映射在 [rawStart, rawDone] 内；无法计算时 raw 保持 rawStart。
func pullImageStream(
	ctx context.Context,
	client *http.Client,
	img imageRef,
	rawStart, rawDone int16,
	onProgress func(raw int16, message string),
) error {
	q := url.Values{}
	q.Set("fromImage", img.Repo)
	q.Set("tag", img.Tag)
	endpoint := "http://docker/images/create?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	if auth := dockerRegistryAuth(registryOf(img.Ref)); auth != "" {
		req.Header.Set("X-Registry-Auth", auth)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("docker pull %s: HTTP %d %s", img.Ref, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	type layer struct {
		current int64
		total   int64
	}
	layers := make(map[string]*layer)
	var mu sync.Mutex
	lastAt := time.Time{}
	report := func(force bool) {
		if onProgress == nil {
			return
		}
		mu.Lock()
		var cur, total int64
		for _, l := range layers {
			cur += l.current
			if l.total > 0 {
				total += l.total
			}
		}
		mu.Unlock()
		if !force && time.Since(lastAt) < 500*time.Millisecond {
			return
		}
		lastAt = time.Now()
		raw := rawStart
		msg := "拉取镜像 " + img.Service
		if total > 0 {
			if cur > total {
				cur = total
			}
			raw = rawStart + int16(cur*(int64(rawDone-rawStart))/total)
			if raw > rawDone {
				raw = rawDone
			}
			msg = fmt.Sprintf("拉取镜像 %s %d%%（%s / %s）", img.Service, cur*100/total, formatBytes(cur), formatBytes(total))
		}
		onProgress(raw, msg)
	}

	dec := json.NewDecoder(bufio.NewReader(resp.Body))
	for {
		var ev pullProgress
		if err := dec.Decode(&ev); err != nil {
			if err == io.EOF {
				break
			}
			return fmt.Errorf("解析 docker pull 进度失败: %w", err)
		}
		if ev.Error != "" {
			return fmt.Errorf("docker pull %s 失败: %s", img.Ref, ev.Error)
		}
		if ev.ID != "" && ev.ProgressDetail.Total > 0 {
			mu.Lock()
			l := layers[ev.ID]
			if l == nil {
				l = &layer{}
				layers[ev.ID] = l
			}
			if ev.ProgressDetail.Current > l.current {
				l.current = ev.ProgressDetail.Current
			}
			if ev.ProgressDetail.Total > l.total {
				l.total = ev.ProgressDetail.Total
			}
			mu.Unlock()
			report(false)
		}
	}
	report(true)
	return nil
}

// prepullImages 尝试用 Docker API 预拉缺失镜像并上报真实字节进度。
// 任何失败都返回错误，由调用方回退原 tag-release.sh 路径（不阻断更新）。
func (a *agentPlatform) prepullImages(ctx context.Context, images []imageRef) error {
	var missing []imageRef
	for _, img := range images {
		if !a.imagePresent(ctx, img.Ref) {
			missing = append(missing, img)
		}
	}
	if len(missing) == 0 {
		reportProgress(ctx, releaseupdate.ProgPullDone, releaseupdate.StepPullImages, "镜像已就绪")
		return nil
	}
	client := dockerAPIClient()
	start := int64(releaseupdate.ProgPullStart)
	end := int64(releaseupdate.ProgPullDone)
	span := end - start
	for i, img := range missing {
		lo := int16(start + span*int64(i)/int64(len(missing)))
		hi := int16(start + span*int64(i+1)/int64(len(missing)))
		if err := pullImageStream(ctx, client, img, lo, hi, func(raw int16, msg string) {
			reportProgress(ctx, raw, releaseupdate.StepPullImages, msg)
		}); err != nil {
			return err
		}
	}
	reportProgress(ctx, releaseupdate.ProgPullDone, releaseupdate.StepPullImages, "镜像拉取完成")
	return nil
}
