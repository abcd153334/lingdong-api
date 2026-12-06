package task

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/ssrf"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/storage"
)

// 产物转存参数：下载超时、单产物上限、files 到期清理天数兜底值。
const (
	artifactFetchTimeout = 10 * time.Minute
	artifactMaxBytes     = 512 << 20
	artifactRetentionDef = 7
)

// artifactURLs 归一产物链接列表：ResultURLs 优先，为空时折叠兼容字段 ResultURL。
func artifactURLs(st *relay.TaskStatus) []string {
	out := make([]string, 0, len(st.ResultURLs)+1)
	for _, u := range st.ResultURLs {
		if s := strings.TrimSpace(u); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		if s := strings.TrimSpace(st.ResultURL); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// artifactKey 返回产物在存储后端的对象 key：**一律** artifacts/{uid}/{tid}/{idx}（含 idx=0）。
//
// 为什么不再有「单产物省掉 idx」的分支（P1-09）：那条分支让「先出一个产物、后补一个」
// 的任务在本地存储后端必然失败——第一个产物写成了 artifacts/{uid}/{tid} 这个**普通文件**，
// 第二个产物 Put 时 MkdirAll(filepath.Dir(...)) 要把它当目录用，返回 ENOTDIR
// （S3/MinIO 没有目录概念，所以测试环境测不出来，本地必现）。
//
// 存量对象不迁移：读取走 files.storage_path 这个绝对路径，历史 key 继续可读；
// 只有新写入按新规则。迁移对象反而会在灰度期制造「文件丢失」的假象。
func artifactKey(t *model.Task, idx int) string {
	return fmt.Sprintf("artifacts/%d/%d/%d", t.UserID, t.ID, idx)
}

// artifactExpiry 返回产物到期时间（未开启保留策略时返回 nil）。
func artifactExpiry() *time.Time {
	days, keep := fileRetentionDays()
	if !keep {
		return nil
	}
	e := time.Now().Add(time.Duration(days) * 24 * time.Hour)
	return &e
}

// artifactTransferConcurrency 是单任务多产物转存的并发度。
//
// 取 4：单件上限 512MiB，10 并发最坏 5GiB 在飞，会抢出口带宽与连接池；
// 而真实任务通常 1–4 件产物（SUNO 两首、多图 2–4 张、多段视频 2 段），4 并发一轮就完。
const artifactTransferConcurrency = 4

// artifactRetryDelay 是「瞬时失败」后重试一次的间隔。
//
// 只重试一次：转存失败本来就有"下一轮补"的兜底，这里只是为了吃掉一次连接抖动，
// 不是为了在 Succeed 里做长重试（那会把分布式锁持有时间拉长）。
const artifactRetryDelay = 200 * time.Millisecond

// transferArtifactWithRetry 在瞬时失败时重试一次（确定性失败不重试）。
func transferArtifactWithRetry(ctx context.Context, t *model.Task, url string, idx int) (uint64, bool) {
	for attempt := 0; attempt < 2; attempt++ {
		id, ok, transient := transferArtifactAt(ctx, t, url, idx)
		if ok || !transient {
			return id, ok
		}
		if attempt == 0 {
			select {
			case <-ctx.Done():
				return 0, false
			case <-time.After(artifactRetryDelay):
			}
		}
	}
	return 0, false
}

// transferArtifactAt 把单个上游产物转存到当前存储后端并落 files 行。
//
// 第三项 transient 表示「这次失败值得重试一次」：网络错误 / 上游 5xx / 存储瞬时故障。
// 4xx、SSRF 拦截、超上限、长度未知都是确定性结论 —— 重试只会再打一次上游。
//
// 删除语义（B3）：只有「本次新写入的对象」在 **files 插入失败且不是唯一键冲突** 时才删除。
// 唯一键冲突意味着另一轮已经转存过同一个 (task_id, artifact_index) ——
// 那一行很可能正被用户下载，删对象等于让在途下载 500。
func transferArtifactAt(ctx context.Context, t *model.Task, artifactURL string, idx int) (uint64, bool, bool) {
	link := strings.TrimSpace(artifactURL)
	if link == "" {
		return 0, false, false
	}
	if ssrf.ValidatePublicURLResolved(ctx, link) != nil {
		return 0, false, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return 0, false, false
	}
	resp, err := ssrf.SafeClient(artifactFetchTimeout).Do(req)
	if err != nil {
		return 0, false, true
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		// 5xx 是瞬时（上游/网关抖），4xx 是确定性（链接过期、权限）。
		return 0, false, resp.StatusCode >= 500
	}
	if resp.ContentLength <= 0 {
		// 长度未知时不转存（S3 兼容端点要求 Content-Length），交由 /content 实时代理。
		//
		// 必须显式计数：这条分支以前完全静默，线上表现是「产物列表永远为空」而
		// 没有任何信号说明是"上游没给 Content-Length"——回源通路本来能兜住它。
		metrics.Inc(metrics.NameArtifactStoreFailures, "reason", "no_length")
		return 0, false, false
	}
	if resp.ContentLength > artifactMaxBytes {
		// 超上限不转存：先拒再传，而不是传完靠计数器发现超限再删——那时已经把
		// 几百 MB 拖过一遍网络，还留下一个必然要删的对象。
		return 0, false, false
	}
	ct := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])
	if ct == "" {
		ct = "application/octet-stream"
	}
	// 先嗅探前 512 字节：大量 CDN 把 png/mp4 标成 application/octet-stream，
	// 而链接又可能没有扩展名；只信响应头会让产物在详情里永远显示成「文件」。
	prefix := make([]byte, 512)
	n, _ := io.ReadFull(resp.Body, prefix)
	if n > 0 {
		ct = sniffArtifactContentType(ct, prefix[:n])
	}
	body := io.MultiReader(bytes.NewReader(prefix[:n]), resp.Body)
	key := artifactKey(t, idx)
	// 长度只认 resp.ContentLength：Put 内部按 io.LimitReader(r, size) 读取，
	// 外面再套一层 LimitReader 只会在「声明长度 > 实际上限」时把读取截断，
	// 让驱动报出一个长度不符的错误 —— 那会被折叠成「存储不可用」，看不出真因。
	ref, err := storage.PutActive(ctx, key, body, resp.ContentLength, ct)
	if err != nil {
		logStoreFailure(t, idx, err)
		return 0, false, true
	}

	row := &model.File{
		TaskID: t.ID, ArtifactIndex: idx, UserID: t.UserID,
		Filename: artifactNameWithExt(link, t.ID, ct), SizeBytes: resp.ContentLength,
		StorageBackend: ref.Backend, StorageBucket: ref.Bucket, StorageKey: ref.Key,
		ContentType: ct, ExpiresAt: artifactExpiry(),
	}
	if err := db.DB.WithContext(ctx).Create(row).Error; err != nil {
		// 唯一键冲突 = 另一轮已写成功：复用它，**绝不删对象**（可能正在被下载）。
		if pgerr.IsUnique(err) {
			if id, ok := existingArtifactID(ctx, t.ID, idx); ok {
				return id, true, false
			}
		}
		if _, derr := storage.DeleteRefVerified(ctx, ref); derr != nil {
			logger.L().Warn("产物补偿删除失败，可能留下孤儿对象",
				zap.String("backend", ref.Backend), zap.String("bucket", ref.Bucket),
				zap.String("key", ref.Key), zap.Error(derr))
		}
		return 0, false, true
	}
	return row.ID, true, false
}

// existingArtifactID 在 files 插入撞唯一键后回查既有行。
//
// 单独成函数是为了让两个调用点（链接产物 / 文本产物）用同一套回查口径：
// 一边按 (task_id, artifact_index) 查、另一边按别的条件查，就会出现
// 「链接产物复用成功、文本产物判定失败」的不对称行为。
func existingArtifactID(ctx context.Context, taskID uint64, idx int) (uint64, bool) {
	var exist model.File
	if err := db.DB.WithContext(ctx).
		Where("task_id = ? AND artifact_index = ?", taskID, idx).First(&exist).Error; err != nil {
		return 0, false
	}
	return exist.ID, true
}

// 唯一索引冲突（23505）判据见 pkg/pgerr：本包曾留一份同名实现，
// 与 billing / order 各写一份的后果是"同一件事有的地方当幂等、有的地方当故障"。

// storeFailWindow 是产物转存失败日志的去重窗口。
//
// 转存失败的调用方是「任务成功结算」这一条路径，重试/复查会让同一原因在短时间内
// 反复出现（每个终态任务一条）；不去重会在配置事故时把日志刷成一片，
// 真正有用的那一条反而被冲掉。计数不受去重影响（指标每一次都加）。
const storeFailWindow = time.Minute

var (
	storeFailMu   sync.Mutex
	storeFailSeen = map[string]time.Time{}
)

// logStoreFailure 记录一次产物转存失败：同一原因 1 分钟只打一条 Error，其余只计数。
//
// 转存失败**不改任务终态**（用户仍能通过 /contents 实时回源取到产物），
// 所以除了这条日志与计数，没有任何地方会报警 —— 少了它，存储配置事故的表现是
// 「产物列表永远为空」，而用户只是觉得"有点慢"。
func logStoreFailure(t *model.Task, idx int, err error) {
	reason := storeFailureReason(err)
	metrics.Inc(metrics.NameArtifactStoreFailures, "reason", reason)

	now := time.Now()
	storeFailMu.Lock()
	if last, ok := storeFailSeen[reason]; ok && now.Sub(last) < storeFailWindow {
		storeFailMu.Unlock()
		return
	}
	if len(storeFailSeen) > 64 {
		// 原因档只有几个，这里纯属防御：错误原文若带上游地址，键会更碎。
		storeFailSeen = map[string]time.Time{}
	}
	storeFailSeen[reason] = now
	storeFailMu.Unlock()

	logger.L().Error("任务产物转存失败（按原因 1 分钟去重；产物仍可实时回源）",
		zap.Uint64("task_id", t.ID), zap.Int("index", idx),
		zap.String("reason", reason), zap.Error(err))
}

// storeFailureReason 把存储错误折成有限的几个档（指标标签用，不含上游地址）。
func storeFailureReason(err error) string {
	switch {
	case errors.Is(err, storage.ErrNotConfigured):
		return "not_configured"
	case errors.Is(err, storage.ErrBackendGone), errors.Is(err, storage.ErrBackendMissing):
		return "backend_missing"
	case storage.IsTimeout(err):
		return "timeout"
	case errors.Is(err, storage.ErrUnavailable):
		return "unavailable"
	}
	return "error"
}

// saveTextArtifactAt 把文本产物（歌词）直接落盘为 text/plain 文件。
//
// 文本没有可下载的链接，不能用 transferArtifactAt；复用同一个 /content 下载通路
// （ArtifactAt 只认 storage_path + content_type），因此不需要新表、新列。
func saveTextArtifactAt(ctx context.Context, t *model.Task, text string, idx int) (uint64, bool) {
	const ct = "text/plain; charset=utf-8"
	key := artifactKey(t, idx)
	size := int64(len(text))
	ref, err := storage.PutActive(ctx, key, strings.NewReader(text), size, ct)
	if err != nil {
		logStoreFailure(t, idx, err)
		return 0, false
	}
	row := &model.File{
		TaskID: t.ID, ArtifactIndex: idx, UserID: t.UserID,
		Filename: fmt.Sprintf("task-%d-%d.txt", t.ID, idx), SizeBytes: size,
		StorageBackend: ref.Backend, StorageBucket: ref.Bucket, StorageKey: ref.Key,
		ContentType: ct, ExpiresAt: artifactExpiry(),
	}
	if err := db.DB.WithContext(ctx).Create(row).Error; err != nil {
		if pgerr.IsUnique(err) {
			if id, ok := existingArtifactID(ctx, t.ID, idx); ok {
				return id, true // 同上：唯一键冲突不删对象
			}
		}
		if _, derr := storage.DeleteRefVerified(ctx, ref); derr != nil {
			logger.L().Warn("产物补偿删除失败，可能留下孤儿对象",
				zap.String("backend", ref.Backend), zap.String("bucket", ref.Bucket),
				zap.String("key", ref.Key), zap.Error(derr))
		}
		return 0, false
	}
	return row.ID, true
}

// ArtifactStream 是一次产物读取的结果（可能只覆盖对象的一段区间）。
type ArtifactStream struct {
	Body        io.ReadCloser
	Size        int64 // 本次返回的字节数（区间长度；未知为 -1）
	Total       int64 // 对象总长度（未知为 -1）
	ContentType string
}

// ErrRangeNotSatisfiable 表示 Range 起点超出对象长度（对外 416）。
var ErrRangeNotSatisfiable = errors.New("task: 请求的字节范围不可满足")

// ErrContentNotStored 表示该任务从来没有成功转存过任何产物（允许回源上游一次）。
//
// 与 ErrContentGone 的分工是**行为**而不是文案：两者对外都是 410，
// 但只有「从未转存」允许回源 —— 过期/已清理的产物回源会让保留期彻底失效。
//
// 判据必须是 tasks.artifact_count 而不是「有没有 files 行」：清理会物理删除 files 行，
// 用行数判断会让「已清理」重新变成「从未转存」。
var ErrContentNotStored = errors.New("task: 产物从未转存")

// ErrArtifactNotFound 表示该 key/序号不在产物清单里（对外 404）。
//
// 与 ErrContentGone（410）分开：410 是「这份产物曾经存在、现在永久没了」，
// 而这个序号**从来不在清单里**（写错序号、或多产物任务按单产物枚举）。
// 合成 410 时客户端会以为任务已过期，于是不再重新取清单 —— 而清单就在那里。
var ErrArtifactNotFound = errors.New("task: 产物序号不存在")

// ErrStorageUnavailable 表示产物记录指向的存储后端已不可用（配置缺失/桶缺失/后端已移除）。
//
// 必须与 ErrContentGone（410）分开：410 的语义是「这份产物永久没了，别再试」，
// 而这里对象还在桶里，补好配置就能读 —— 对外必须是 503（可重试/报障）。
// 折叠成 410 的事故形态：运维把桶配错，所有人看到的都是「文件已过期」，
// 于是没人去查配置，产物被当成已清理的数据。
//
// 与 /v1/files/{id}/content 的口径一致（见 controller/file.go 的 uploadFailDefOf）。
var ErrStorageUnavailable = errors.New("task: 产物所在的存储后端不可用")

// artifactOpenErr 把存储层的打开失败归一到「可重试」与「已消失」两类。
//
// 判据只有这一处：读路径（区间/全量）各自写一遍时，必然出现
// 「区间读报 503、全量读报 410」这种同一份产物两种结论。
func artifactOpenErr(err error) error {
	switch {
	case errors.Is(err, storage.ErrBackendMissing),
		errors.Is(err, storage.ErrBackendGone),
		errors.Is(err, storage.ErrBucketMissing),
		errors.Is(err, storage.ErrNotConfigured):
		return ErrStorageUnavailable
	default:
		return ErrContentGone
	}
}

// readableArtifacts 返回该任务当前可读的产物行（产物读取的唯一入口）。
//
// 过滤判据只有 model.Readable 一处，与清单/调用记录共用：
// 两处各写一遍过期判断时，只要有一处忘掉，就会出现
// 「清单列了 2 个、点第 2 个 410」或「序号错位」。
func readableArtifacts(ctx context.Context, taskID uint64) ([]model.File, error) {
	var rows []model.File
	if err := db.DB.WithContext(ctx).
		Where("task_id = ?", taskID).
		Order("artifact_index ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return model.Readable(rows, time.Now()), nil
}

// HeadArtifact 只返回产物的元信息（字节数与 MIME），**不打开对象**。
//
// 为什么必须单独一条路：产物是 512MB 级视频，而 HEAD 探活（`curl -I`、CDN 预热、
// 播放器预检）是常态。c.DataFromReader 在 HEAD 下只抑制响应体，存储侧仍会把
// 整个对象读一遍 —— 一次探测等于一次全量下载，还会白烧出站流量。
//
// 与 OpenArtifactAt 的分工只在「读不读字节」，判定完全一致（可读切片 + 同一序号），
// 所以两个方法对同一个 idx 不会给出不同结论。
//
// 不与上游回源联动：一次探测不该打出站请求。从未转存的产物在 HEAD 上直接按
// 「不可用」处理，GET 才走回源。
func HeadArtifact(ctx context.Context, t *model.Task, idx int) (int64, string, error) {
	rows, err := readableArtifacts(ctx, t.ID)
	if err != nil {
		logger.L().Warn("读取产物清单失败", zap.Uint64("task_id", t.ID), zap.Error(err))
		return 0, "", err
	}
	if idx < 0 || idx >= len(rows) {
		if t.ArtifactCount == 0 {
			return 0, "", ErrContentNotStored
		}
		if idx >= 0 && idx < t.ArtifactCount {
			return 0, "", ErrContentGone
		}
		return 0, "", ErrArtifactNotFound
	}
	f := rows[idx]
	size := f.SizeBytes
	if size < 0 {
		size = 0
	}
	return size, f.EffectiveContentType(), nil
}

// OpenArtifactAt 打开指定产物的 [start, start+length) 区间；length <= 0 表示到对象末尾。
//
// 为什么需要它：产物是 512MB 级视频，播放器拖动进度条会发 Range 请求；
// 不支持 Range 就只能整段重下（每次拖动都是 512MB 出口流量）。
//
// 不支持区间读取的存储后端（未实现 storage.RangeOpener）会退化为「打开全量 + 跳过前缀」，
// 语义仍然正确，只是多读了一些字节。
func OpenArtifactAt(ctx context.Context, t *model.Task, idx int, start, length int64) (*ArtifactStream, error) {
	// 序号直接索引「可读切片」：清单也是按同一份切片稠密编号的，
	// 因此不存在「SQL 序号」与「过滤后序号」两套口径。
	rows, err := readableArtifacts(ctx, t.ID)
	if err != nil {
		// 数据库故障不是「产物没了」：410 会让客户端永久放弃，
		// 而这只是我们这边一时读不到（原样上抛 → 500/503，可重试）。
		logger.L().Warn("读取产物清单失败", zap.Uint64("task_id", t.ID), zap.Error(err))
		return nil, err
	}
	if idx < 0 || idx >= len(rows) {
		if t.ArtifactCount == 0 {
			return nil, ErrContentNotStored
		}
		// 稠密编号是 0..artifact_count-1：落在区间内说明**曾经存在**，
		// 现在读不到只可能是被清理/过期（410，别再试）；
		// 落在区间外说明这个序号从来没出现过（404，去重新取清单）。
		if idx >= 0 && idx < t.ArtifactCount {
			return nil, ErrContentGone
		}
		return nil, ErrArtifactNotFound
	}
	f := rows[idx]
	// 归属按记录走：切换过后端/桶之后，这条产物仍在**当初写入的那个位置**上。
	ref := storage.Ref{Backend: f.StorageBackend, Bucket: f.StorageBucket, Key: f.StorageKey}
	if start < 0 {
		start = 0
	}
	total := f.SizeBytes
	if total < 0 {
		total = -1
	}
	// 起点越界必须 416：返回 200 + 空体会让播放器认为「文件是空的」。
	if total > 0 && start >= total {
		return &ArtifactStream{Total: total, ContentType: f.EffectiveContentType()}, ErrRangeNotSatisfiable
	}
	want := int64(-1)
	if length > 0 {
		want = length
		if total > 0 && start+want > total {
			want = total - start
		}
	}
	if total > 0 {
		body, err := storage.OpenRangeRef(ctx, ref, start, want)
		switch {
		case err == nil:
			size := want
			if size < 0 && total > start {
				size = total - start
			}
			return &ArtifactStream{Body: body, Size: size, Total: total, ContentType: f.EffectiveContentType()}, nil
		case errors.Is(err, storage.ErrRangeUnsupported):
			// 落到下面的「全量 + 跳过前缀」：语义正确，只是多读一些字节。
		default:
			return nil, artifactOpenErr(err)
		}
	}
	// 降级：打开全量，跳过前 start 字节。
	body, size, err := storage.OpenRef(ctx, ref)
	if err != nil {
		return nil, artifactOpenErr(err)
	}
	if start > 0 {
		if _, err := io.CopyN(io.Discard, body, start); err != nil {
			body.Close()
			return nil, ErrContentGone
		}
	}
	out := &ArtifactStream{Body: body, Total: size, ContentType: f.EffectiveContentType()}
	switch {
	case want > 0:
		out.Size = want
		out.Body = &limitedReadCloser{Reader: io.LimitReader(body, want), Closer: body}
	case size > 0:
		out.Size = size - start
	default:
		out.Size = -1
	}
	return out, nil
}

// limitedReadCloser 把 LimitReader 与底层流句柄的关闭合并。
type limitedReadCloser struct {
	io.Reader
	io.Closer
}

// ArtifactEntry 是对外产物清单的一项。
//
// 类型别名而不是再定义一份结构体：调用详情（logs.ArtifactRef）与开放 API 用的是
// 同一份产物，形状必须逐字相同（含 kind），否则前端要写三套映射。
type ArtifactEntry = model.Artifact

// ArtifactsOf 返回任务已转存的产物清单（按 artifact_index 升序；已过期的项不计入）。
//
// 归一规则（跳过过期、稠密重编号、生效 MIME、渲染档）只有 model.ArtifactListing 一处；
// 这里只负责查库。
func ArtifactsOf(ctx context.Context, taskID uint64) ([]ArtifactEntry, error) {
	var rows []model.File
	if err := db.DB.WithContext(ctx).
		Where("task_id = ?", taskID).
		Order("artifact_index ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return model.ArtifactListing(rows, time.Now()), nil
}

// ArtifactRowsByTask 批量返回一页任务的产物（task_id → 清单，序号升序）。
//
// 列表页的 result_url 需要每条任务的首个产物，逐条调 ArtifactsOf 就是 N+1
// （一页 20 条 = 20 次查询）。这里一次 IN 查询解决；空 ids 直接返回空 map，不打库。
// 归一仍走 model.ArtifactListing，与详情接口同一套规则。
func ArtifactRowsByTask(ctx context.Context, ids []uint64) (map[uint64][]ArtifactEntry, error) {
	out := make(map[uint64][]ArtifactEntry, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []model.File
	if err := db.DB.WithContext(ctx).
		Where("task_id IN ?", ids).
		Order("task_id ASC, artifact_index ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	grouped := make(map[uint64][]model.File, len(ids))
	for i := range rows {
		grouped[rows[i].TaskID] = append(grouped[rows[i].TaskID], rows[i])
	}
	now := time.Now()
	for tid, rs := range grouped {
		out[tid] = model.ArtifactListing(rs, now)
	}
	return out, nil
}

// OpenUpstreamArtifact 按设计 §4.7.5「降级代理模式实时拉上游」打开第 idx 个上游产物流。
//
// 调用条件被刻意收窄到**一个**：该任务一条产物都没转存成功（ErrContentNotStored）。
// 旧实现的调用条件是「本地打开失败」—— 过期、对象缺失、存储抖动都会命中，
// 于是产物过期后仍能从上游拿到文件，保留期形同虚设。
//
// idx 必须透传：多产物任务（SUNO 一次两首、多米多视频）的链接本来就都在
// artifact_manifest 里（零出站可取），硬编码 0 会让第 2 件起永远 410 ——
// 明明是"链接在手、只是没转存"，用户看到的是"产物不存在"。
// 非成功态、链接缺失、非公网地址或上游非 2xx 一律返回 ErrContentGone。
func OpenUpstreamArtifact(ctx context.Context, t *model.Task, idx int) (io.ReadCloser, int64, string, error) {
	url, err := ResultURLAt(ctx, t, idx)
	if err != nil {
		return nil, 0, "", err
	}
	if ssrf.ValidatePublicURLResolved(ctx, url) != nil {
		return nil, 0, "", ErrContentGone
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, "", ErrContentGone
	}
	resp, err := ssrf.SafeClient(artifactFetchTimeout).Do(req)
	if err != nil {
		return nil, 0, "", ErrContentGone
	}
	if resp.StatusCode/100 != 2 {
		resp.Body.Close()
		return nil, 0, "", ErrContentGone
	}
	ct := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])
	if ct == "" {
		ct = "application/octet-stream"
	}
	size := resp.ContentLength
	if size <= 0 {
		size = -1
	}
	return resp.Body, size, ct, nil
}

// PurgeArtifacts 清理到期任务产物（对象 + 记录）。
//
// 循环、复核与统计只有 storage.PurgeExpired 一份实现；这里只回答
// 「取哪些行、删哪张表、被挡住多少」—— 与上传件清理共用同一套删除判据。
//
// 候选集按「后端仍可构建 + 位置完整」过滤（防饿死），被过滤掉的行数单独 COUNT。
// 注意：只删 files 行，**不动 tasks.artifact_count** —— 那个计数是「这任务曾经有产物」
// 的唯一记录，删掉它会让已清理的产物重新被当成「从未转存」而回源上游。
func PurgeArtifacts(ctx context.Context, batch int) (storage.PurgeStats, error) {
	usable := storage.UsableBackends()
	return storage.PurgeExpired(ctx, batch, storage.PurgeOps{
		Kind: "artifact",
		Pick: func(ctx context.Context, limit int) ([]storage.PurgeRow, error) {
			var rows []model.File
			err := db.DB.WithContext(ctx).
				Where("expires_at IS NOT NULL AND expires_at <= now()").
				Where("storage_backend IN ?", usable).
				Where("storage_backend = 'none' OR storage_bucket <> ''").
				Order("expires_at ASC, id ASC").Limit(limit).Find(&rows).Error
			if err != nil {
				return nil, err
			}
			out := make([]storage.PurgeRow, 0, len(rows))
			for i := range rows {
				out = append(out, storage.PurgeRow{
					// files 的主键是 uint64，统一转字符串交给通用循环。
					ID:    strconv.FormatUint(rows[i].ID, 10),
					Bytes: rows[i].SizeBytes,
					Ref: storage.Ref{
						Backend: rows[i].StorageBackend,
						Bucket:  rows[i].StorageBucket,
						Key:     rows[i].StorageKey,
					},
				})
			}
			return out, nil
		},
		DeleteRow: func(ctx context.Context, id string) (int64, error) {
			res := db.DB.WithContext(ctx).Delete(&model.File{}, "id = ?", id)
			return res.RowsAffected, res.Error
		},
		Blocked: func(ctx context.Context) (map[string]int64, error) {
			return countBlockedArtifacts(ctx, usable)
		},
	})
}

// countBlockedArtifacts 统计「到期但没进候选集」的产物行，按原因分档。
func countBlockedArtifacts(ctx context.Context, usable []string) (map[string]int64, error) {
	out := map[string]int64{}
	var n int64
	if err := db.DB.WithContext(ctx).Model(&model.File{}).
		Where("expires_at IS NOT NULL AND expires_at <= now() AND storage_backend NOT IN ?", usable).
		Count(&n).Error; err != nil {
		return nil, err
	}
	if n > 0 {
		out["backend"] = n
	}
	n = 0
	if err := db.DB.WithContext(ctx).Model(&model.File{}).
		Where("expires_at IS NOT NULL AND expires_at <= now() AND storage_backend IN ? AND storage_backend <> 'none' AND storage_bucket = ''", usable).
		Count(&n).Error; err != nil {
		return nil, err
	}
	if n > 0 {
		out["bucket"] = n
	}
	return out, nil
}

// fileRetentionDays 读取 files 任务产物保留天数；未配置/非正值表示不设过期（不自动清理）。
//
// 缺键按「不删」处理：旧实现缺键默认 7 天并立即开始删产物 —— 一个没跑过 seed 的库
// 会在无人配置的情况下静默删除数据。「没配置」不能等价于「删 7 天前的产物」。
// 管理接口的校验要求该键 ≥1，所以「关闭自动清理」只能靠不写这个键（运维手工）。
func fileRetentionDays() (int64, bool) {
	raw, ok := conf.System().Get("file_retention_days")
	if !ok {
		logger.L().Warn("file_retention_days 未配置：产物不设过期时间（不会自动清理）")
		return 0, false
	}
	var days int64
	if err := json.Unmarshal(raw, &days); err != nil || days <= 0 {
		return 0, false
	}
	return days, true
}

// artifactName 由产物链接推导文件名（缺省用 task-{id}）。
func artifactName(link string, taskID uint64) string {
	if u, err := url.Parse(link); err == nil {
		if base := path.Base(u.Path); base != "" && base != "/" && base != "." {
			return truncate(base, 255)
		}
	}
	return fmt.Sprintf("task-%d", taskID)
}

// artifactNameWithExt 在文件名没有扩展名时按 MIME 补一个常见后缀。
//
// 读侧 EffectiveContentType 会用文件名补 MIME；写侧 sniff 出 image/png 但文件名
// 是 task-123 时，补成 task-123.png 才能让历史读路径和前端类型判定一致。
func artifactNameWithExt(link string, taskID uint64, ct string) string {
	name := artifactName(link, taskID)
	if path.Ext(name) != "" {
		return name
	}
	if ext := artifactExt(ct); ext != "" {
		return truncate(name+ext, 255)
	}
	return name
}

// artifactExt 返回常见可预览 MIME 的扩展名（只覆盖 mediaExtMIME 的同族）。
func artifactExt(ct string) string {
	base := strings.ToLower(strings.TrimSpace(ct))
	if i := strings.IndexByte(base, ';'); i >= 0 {
		base = strings.TrimSpace(base[:i])
	}
	switch base {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/avif":
		return ".avif"
	case "video/mp4":
		return ".mp4"
	case "video/webm":
		return ".webm"
	case "video/quicktime":
		return ".mov"
	case "audio/mpeg":
		return ".mp3"
	case "audio/wav", "audio/x-wav":
		return ".wav"
	case "audio/mp4":
		return ".m4a"
	case "audio/ogg":
		return ".ogg"
	case "audio/flac":
		return ".flac"
	case "text/plain":
		return ".txt"
	case "application/json":
		return ".json"
	}
	return ""
}

// sniffArtifactContentType 在声明类型不可用时用前 512 字节嗅探可预览类型。
func sniffArtifactContentType(declared string, prefix []byte) string {
	base := strings.ToLower(strings.TrimSpace(declared))
	if i := strings.IndexByte(base, ';'); i >= 0 {
		base = strings.TrimSpace(base[:i])
	}
	if base != "" && !strings.HasSuffix(base, "octet-stream") {
		return declared
	}
	sniff := strings.ToLower(strings.TrimSpace(http.DetectContentType(prefix)))
	if i := strings.IndexByte(sniff, ';'); i >= 0 {
		sniff = strings.TrimSpace(sniff[:i])
	}
	switch {
	case strings.HasPrefix(sniff, "image/"),
		strings.HasPrefix(sniff, "video/"),
		strings.HasPrefix(sniff, "audio/"),
		sniff == "text/plain",
		sniff == "application/json":
		return sniff
	}
	return declared
}

// ResultURLAt 实时向上游解析第 idx 个产物链接（未转存/已清理时的降级代理）。
//
// 走 relay.PollTaskOf 而不是 ta.PollTask：多路径协议（可灵 5 条提交路径对应不同查询路径）
// 必须带上 subtask_kind 才能查对端点。非成功态、越界、链接非 http(s) 一律 ErrContentGone。
func ResultURLAt(ctx context.Context, t *model.Task, idx int) (string, error) {
	if t.Status != StatusSucceeded {
		return "", ErrContentGone
	}
	// 清单优先：零出站、顺序与对外序号一一对应。只有 B3 之前的老任务没有清单。
	if u, ok := ResultURLAtFromManifest(t, idx); ok {
		if u == "" {
			return "", ErrContentGone
		}
		return u, nil
	}
	if t.UpstreamTaskID == "" {
		return "", ErrContentGone
	}
	ta, ok := relay.GetTaskAdapter(t.Platform)
	if !ok {
		return "", ErrContentGone
	}
	var ch model.Channel
	if err := db.DB.WithContext(ctx).First(&ch, t.ChannelID).Error; err != nil {
		return "", ErrContentGone
	}
	ref, err := relay.PickKey(&ch, nil)
	if err != nil {
		return "", ErrContentGone
	}
	st, err := relay.PollTaskOf(ctx, ta, relay.ChannelConfigFor(&ch, ref.Key), &relay.TaskPollRequest{
		UpstreamTaskID: t.UpstreamTaskID, SubKind: t.SubTaskKind,
	})
	if err != nil || st == nil {
		if err != nil {
			// 取产物是用户正在等的同步请求：一枚 401 的 key 会让他每次都失败，
			// 而失败文案只是"产物不存在"，排查方向完全错。冷掉它，下一次换一把。
			relay.CoolKeyIfAuth(&ch, ref, err)
		}
		return "", ErrContentGone
	}
	urls := artifactURLs(st)
	if idx < 0 || idx >= len(urls) {
		return "", ErrContentGone
	}
	u := urls[idx]
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return "", ErrContentGone
	}
	return u, nil
}

// ResultURLAtFromManifest 从产物清单取第 idx 个产物的上游链接（**零上游请求**）。
//
// 为什么优先用清单：清单是转存时的快照，顺序与 /contents/{i} 的对外序号一一对应；
// 而实时查上游拿到的是「此刻上游返回的顺序」，两者可能不同（上游重排、部分产物过期被摘）。
// 只有清单缺失（B3 之前的老任务）时才回退到实时查询。
func ResultURLAtFromManifest(t *model.Task, idx int) (string, bool) {
	man := parseArtifactManifest(t.ArtifactManifest)
	if len(man) == 0 {
		return "", false
	}
	if idx < 0 || idx >= len(man) {
		return "", true // 有清单但越界：确定没有，不要再去问上游
	}
	e := man[idx]
	if e.Text || strings.TrimSpace(e.URL) == "" {
		return "", true
	}
	if !strings.HasPrefix(e.URL, "http://") && !strings.HasPrefix(e.URL, "https://") {
		return "", true
	}
	return e.URL, true
}
