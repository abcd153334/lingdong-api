package storage

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// ---------- 本地磁盘（none） ----------

// localStore 是本地磁盘后端，根目录来自 STORAGE_DIR。
//
// 它**不读 storage 配置**：配置坏掉时仍要能读本地对象（For("none") 永远可构建），
// 这也是它取代旧 Local() 回落的原因 —— 韧性没有降低，但回落路径只有一条。
type localStore struct {
	root string
	// 列举快照：一次 WalkDir 建索引，后续分页（GC 每个前缀多页）只做二分过滤，
	// 避免每页全盘遍历导致 O(N²)。快照在 store 实例生命周期内有效（Active/ForRef 每次新建实例）。
	listOnce    sync.Once
	listEntries []ListedObject
	listErr     error
}

func (s *localStore) Name() string { return "none" }

// Bucket 本地后端没有桶概念（落库时 *_bucket 列即为空串）。
func (s *localStore) Bucket() string { return "" }

// CheckBucket 对本地后端恒为「可用」。
//
// 根目录不存在不是问题：那意味着还没有任何对象，删除请求本来就无事可做
// （Head 会正常返回 ErrObjectNotFound）。这里只拦「根目录存在但不是目录」这种
// 真正的配置错误。
func (s *localStore) CheckBucket(_ context.Context) (BucketState, error) {
	st, err := os.Stat(s.root)
	if err != nil {
		if os.IsNotExist(err) {
			return BucketState{Exists: true}, nil
		}
		return BucketState{}, err
	}
	if !st.IsDir() {
		return BucketState{}, fmt.Errorf("storage: STORAGE_DIR 不是目录: %s", s.root)
	}
	return BucketState{Exists: true}, nil
}

// Head 只取元信息（删除复核用）；目录不算对象。
func (s *localStore) Head(_ context.Context, key string) (ObjectInfo, error) {
	p, err := s.path(key)
	if err != nil {
		return ObjectInfo{}, err
	}
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return ObjectInfo{}, ErrObjectNotFound
		}
		return ObjectInfo{}, err
	}
	if st.IsDir() {
		return ObjectInfo{}, ErrObjectNotFound
	}
	return ObjectInfo{Size: st.Size(), ModTime: st.ModTime()}, nil
}

// List 按前缀分页列举本地对象（key 为斜杠分隔的相对路径）。
func (s *localStore) List(_ context.Context, prefix, marker string, limit int) (ListPage, error) {
	if limit <= 0 {
		limit = 500
	}
	entries, err := s.snapshotEntries()
	if err != nil {
		return ListPage{}, err
	}
	page := ListPage{}
	// entries 按 Key 递增排序：从第一个 key > marker 的位置开始过滤前缀。
	start := sort.Search(len(entries), func(i int) bool { return entries[i].Key > marker })
	for i := start; i < len(entries); i++ {
		obj := entries[i]
		if !strings.HasPrefix(obj.Key, prefix) {
			continue
		}
		if len(page.Objects) >= limit {
			page.Next = page.Objects[len(page.Objects)-1].Key
			break
		}
		page.Objects = append(page.Objects, obj)
	}
	return page, nil
}

// snapshotEntries 一次性枚举并排序本地全部对象（store 实例内缓存，供分页复用）。
func (s *localStore) snapshotEntries() ([]ListedObject, error) {
	s.listOnce.Do(func() {
		var out []ListedObject
		err := filepath.WalkDir(s.root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(s.root, p)
			if rerr != nil {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return nil
			}
			out = append(out, ListedObject{
				Key: filepath.ToSlash(rel), Size: info.Size(), ModTime: info.ModTime(),
			})
			return nil
		})
		if err != nil {
			if os.IsNotExist(err) {
				s.listEntries = nil
				return
			}
			s.listErr = err
			return
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
		s.listEntries = out
	})
	return s.listEntries, s.listErr
}

func (s *localStore) path(key string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(key))
	if clean == "." || strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return "", fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	return filepath.Join(s.root, clean), nil
}

// Put 写入对象：先写 .part 再原子改名，避免半成品被读到。
//
// 长度按 size 截断读取（与 OSS/COS 驱动同构），并校验实际字节数：
// 客户端声明的长度与真实内容不一致时必须失败，否则「上传成功但文件被截断」
// 会一路走到用户手里。
func (s *localStore) Put(ctx context.Context, key string, r io.Reader, size int64, _ string) error {
	if size <= 0 {
		return ErrNeedLength
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	// 同 key 并发写必须使用各自唯一的临时文件名：固定 `.part` 会互相覆盖导致内容损坏。
	tmpFile, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".part-*")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	f := tmpFile
	n, err := io.Copy(f, io.LimitReader(r, size))
	if err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if n != size {
		os.Remove(tmp)
		return fmt.Errorf("%w: 声明 %d 字节，实际读取 %d 字节", ErrNeedLength, size, n)
	}
	return os.Rename(tmp, p)
}

// Compose 本地拼接：顺序复制各 part 到临时文件，校验字节数后原子改名落盘。
func (s *localStore) Compose(ctx context.Context, destKey, contentType string, parts []ComposePart) error {
	if len(parts) < 2 || destKey == "" {
		return ErrComposeUnsupported
	}
	dest, err := s.path(destKey)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(dest), "."+filepath.Base(dest)+".compose-*")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	cleanup := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmp)
	}
	buf := make([]byte, 256*1024)
	var written int64
	for _, part := range parts {
		if err := ctx.Err(); err != nil {
			cleanup()
			return err
		}
		srcPath, err := s.path(part.Ref.Key)
		if err != nil {
			cleanup()
			return err
		}
		src, err := os.Open(srcPath)
		if err != nil {
			cleanup()
			if os.IsNotExist(err) {
				return ErrObjectNotFound
			}
			return err
		}
		var partRead int64
		for {
			if err := ctx.Err(); err != nil {
				_ = src.Close()
				cleanup()
				return err
			}
			n, readErr := src.Read(buf)
			if n > 0 {
				if _, werr := tmpFile.Write(buf[:n]); werr != nil {
					_ = src.Close()
					cleanup()
					return werr
				}
				partRead += int64(n)
				written += int64(n)
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				_ = src.Close()
				cleanup()
				return readErr
			}
		}
		_ = src.Close()
		if partRead != part.Size {
			cleanup()
			return fmt.Errorf("%w: 分片 %s 声明 %d 字节，实际读取 %d 字节", ErrNeedLength, part.Ref.Key, part.Size, partRead)
		}
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = contentType
	_ = written
	return nil
}

func (s *localStore) Open(_ context.Context, key string) (io.ReadCloser, int64, error) {
	p, err := s.path(key)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, ErrObjectNotFound
		}
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

func (s *localStore) Delete(_ context.Context, key string) error {
	p, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	// 删除后向上清理空父目录（不删存储根）：过期清理留下的空目录长期累积。
	root := filepath.Clean(s.root)
	for dir := filepath.Dir(p); dir != root; dir = filepath.Dir(dir) {
		if !strings.HasPrefix(dir, root+string(os.PathSeparator)) {
			break
		}
		if err := os.Remove(dir); err != nil {
			break
		}
	}
	return nil
}

// OpenRange 按区间打开本地对象（Seek + LimitReader，不读整文件）。
func (s *localStore) OpenRange(_ context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	p, err := s.path(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrObjectNotFound
		}
		return nil, err
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, err
		}
	}
	if length <= 0 {
		return f, nil
	}
	return &limitedReadCloser{Reader: io.LimitReader(f, length), Closer: f}, nil
}

// limitedReadCloser 把 LimitReader 与底层句柄的关闭合并（LimitReader 本身没有 Close）。
type limitedReadCloser struct {
	io.Reader
	io.Closer
}
