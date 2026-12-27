package upgrader

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"lingdong-api/internal/service/releaseupdate"
)

// countingReader 在读取过程中回报累计字节数（用于下载进度）。
type countingReader struct {
	r      io.Reader
	n      int64
	onRead func(n int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.n += int64(n)
		if c.onRead != nil {
			c.onRead(c.n)
		}
	}
	return n, err
}

// 发布包更新不依赖 git：每个 tag 都有 GitHub source archive，
// 包内 VERSION 是发布身份，部署目录只取其中的 deploy/ 运行时文件。
//
// 默认地址可被 LD_ARCHIVE_BASE 覆盖（私有镜像/自建 GitHub 代理）。
const defaultArchiveBase = "https://github.com/abcd153334/lingdong-api/archive/refs/tags"

const maxArchiveBytes = 256 << 20 // 256 MiB，正常源码包远小于此

func archiveBaseURL() string {
	if v := strings.TrimSpace(os.Getenv("LD_ARCHIVE_BASE")); v != "" {
		return v
	}
	return defaultArchiveBase
}

func archiveURL(base, tag string) string {
	return strings.TrimRight(base, "/") + "/" + url.PathEscape(tag) + ".tar.gz"
}

// downloadArchive 下载并解压发布包到 dest，返回解压后的源码根目录。
// GitHub archive 顶层固定是 <repo>-<tag>/，这里统一剥掉第一层。
func downloadArchive(ctx context.Context, src, dest, tag string) (string, error) {
	if err := os.RemoveAll(dest); err != nil {
		return "", fmt.Errorf("清理暂存目录: %w", err)
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return "", fmt.Errorf("创建暂存目录: %w", err)
	}

	client := &http.Client{Timeout: 5 * time.Minute}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载发布包: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载发布包失败：HTTP %d (%s)", resp.StatusCode, src)
	}

	reportProgress(ctx, releaseupdate.ProgFetch, releaseupdate.StepFetchArchive, "开始下载发布包")
	total := resp.ContentLength
	if total > maxArchiveBytes {
		total = maxArchiveBytes
	}
	var lastReported int64
	lastAt := time.Time{}
	onRead := func(downloaded int64) {
		// 本地再节流一次，避免每个 Read 都构造消息；DB 写入由 progressWriter 节流。
		if downloaded-lastReported < 256<<10 && time.Since(lastAt) < time.Second {
			return
		}
		lastReported = downloaded
		lastAt = time.Now()
		raw := releaseupdate.ProgFetch
		msg := "下载发布包 " + formatBytes(downloaded)
		if total > 0 {
			raw = releaseupdate.ProgFetch +
				int16(downloaded*(int64(releaseupdate.ProgArchiveDone-releaseupdate.ProgFetch))/total)
			if raw > releaseupdate.ProgArchiveDone {
				raw = releaseupdate.ProgArchiveDone
			}
			msg += " / " + formatBytes(total)
		}
		reportProgress(ctx, raw, releaseupdate.StepFetchArchive, msg)
	}
	gz, err := gzip.NewReader(io.LimitReader(&countingReader{r: resp.Body, onRead: onRead}, maxArchiveBytes))
	if err != nil {
		return "", fmt.Errorf("发布包不是 gzip: %w", err)
	}
	defer gz.Close()

	if err := extractTarGz(gz, dest); err != nil {
		return "", err
	}
	reportProgress(ctx, releaseupdate.ProgArchiveDone, releaseupdate.StepFetchArchive, "发布包下载完成，校验更新包")
	root, err := archiveRoot(dest)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(filepath.Join(root, "VERSION"))
	if err != nil {
		return "", fmt.Errorf("发布包缺少 VERSION: %w", err)
	}
	got := strings.TrimSpace(string(raw))
	if got != tag {
		return "", fmt.Errorf("发布包版本不一致：VERSION=%q，目标=%q", got, tag)
	}
	return root, nil
}

// archiveRoot 处理两种解压结果：已剥掉顶层目录，或仍带 <repo>-<tag>/ 顶层。
func archiveRoot(dest string) (string, error) {
	if _, err := os.Stat(filepath.Join(dest, "VERSION")); err == nil {
		return dest, nil
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		return "", err
	}
	if len(entries) == 1 && entries[0].IsDir() {
		return filepath.Join(dest, entries[0].Name()), nil
	}
	return "", errors.New("发布包结构异常：找不到 VERSION")
}

// extractTarGz 安全解压：拒绝绝对路径/..，跳过符号链接与非普通文件。
// 解压时剥掉第一层目录，直接得到源码根。
func copyFileMode(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// copyTree 递归复制普通文件/目录；skip 里的名字在任意层都跳过。
// 不跟随符号链接：发布包和 deploy 都不需要把链接带进新的运行时。
func copyTree(src, dst string, skip map[string]bool) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == src {
			return nil
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if skip[filepath.Base(rel)] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFileMode(path, target, info.Mode()&0o777)
	})
}

func extractTarGz(r io.Reader, dest string) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("读取发布包: %w", err)
		}
		name := strings.TrimPrefix(filepath.ToSlash(hdr.Name), "./")
		parts := strings.Split(name, "/")
		if len(parts) < 2 {
			continue // 顶层目录本身
		}
		rel := strings.Join(parts[1:], "/")
		if rel == "" || rel == "." {
			continue
		}
		target := filepath.Join(dest, filepath.FromSlash(rel))
		if !strings.HasPrefix(target, dest+string(os.PathSeparator)) {
			return fmt.Errorf("发布包含非法路径: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(hdr.Mode)&0o777)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		default:
			// 符号链接、设备文件、硬链接不进入构建目录。
		}
	}
}
