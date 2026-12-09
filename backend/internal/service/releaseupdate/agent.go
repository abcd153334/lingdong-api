package releaseupdate

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
)

// 本文件是**执行器侧**的唯一写入口：领任务、报进度、写回退点、落终态、心跳。
//
// 为什么和执行器放在同一个包里（而不是像旧实现那样让 shell 直连 psql 手写 SQL）：
// 状态机的合法迁移、失败码、终态集合都在本包。让执行器另写一份 UPDATE，就等于
// 让"状态机"有了第二个实现者 —— 而两份 SQL 一定会漂移（`switching` 判死那三条
// 规则就是这么来的）。执行器只被允许**通过这些函数**改库，不能自己拼 SQL。

// ClaimNext 领取一条待执行的任务；没有可领的返回 (nil, nil)。
//
// 判定"能不能领"的三条缺一不可：
//   - `status = queued`：只有排队中的任务可领（staged 要等管理员点重启）；
//   - `executor = 本执行器种类`：开发机的执行器绝不领生产任务；
//   - `target_host` 为空或等于本机：保证"点哪台更新哪台"。
//     判空必须用 `COALESCE(target_host,”) = ”`：该列可空，而 `= ”` 遇到 NULL
//     的结果是 NULL（不是 true）—— 手工 SQL 或旧数据写进 NULL 后，任务会永远
//     躺在 queued 里没人领，且没有任何报错（Sweep 60s 后判 agent_offline）。
//
// 并发安全靠 `FOR UPDATE SKIP LOCKED`：多台机器共库时，别人正锁着的行会被**跳过**
// 而不是等待，于是每台机器立刻拿到自己的那条，不会互相阻塞也不会领到同一条。
//
// 初始状态按 mode 定，不能一律写 fetching：apply 是"包已就绪、直接备份切换"，
// 落到 fetching 会让进度条按 prepare 区间（0–60）换算，一上来就显示 100%。
func (s *Service) ClaimNext(ctx context.Context, executor, host string) (*model.ReleaseUpdateJob, error) {
	executor = NormalizeExecutor(executor)
	const q = `
UPDATE release_update_jobs SET
  status             = CASE WHEN mode = ? THEN ? ELSE ? END,
  step               = CASE WHEN mode = ? THEN ? ELSE ? END,
  progress           = 0,
  started_at         = now(),
  last_heartbeat_at  = now(),
  step_at            = now(),
  attempt            = attempt + 1,
  failure_code       = ''
WHERE id = (
  SELECT id FROM release_update_jobs
   WHERE status = ? AND executor = ? AND (COALESCE(target_host, '') = '' OR target_host = ?)
   ORDER BY requested_at
   FOR UPDATE SKIP LOCKED
   LIMIT 1
)
RETURNING *`
	var job model.ReleaseUpdateJob
	err := s.gdb.WithContext(ctx).Raw(q,
		ModeApply, StatusBackingUp, StatusFetching,
		ModeApply, StatusBackingUp, StatusFetching,
		StatusQueued, executor, host,
	).Scan(&job).Error
	if err != nil {
		return nil, err
	}
	if job.ID == 0 {
		return nil, nil
	}
	return &job, nil
}

// Heartbeat 刷一次任务心跳。
//
// 90 秒没有心跳会被 Sweep 判死（switching 状态下转人工）。构建是分钟级的阻塞调用，
// 所以调用方必须把它放在**独立 goroutine** 里刷 —— 这与旧 shell 实现"起一个独立
// 心跳子进程"是同一个目的，只是 Go 里不需要真的开进程。
func (s *Service) Heartbeat(ctx context.Context, id uint64) error {
	return s.gdb.WithContext(ctx).Model(&model.ReleaseUpdateJob{}).
		Where("id = ?", id).
		Update("last_heartbeat_at", time.Now()).Error
}

// Advance 推进状态与进度（带终态 CAS）。
//
// CAS 谓词用 `finished_at IS NULL` 而不是 `status NOT IN (...)`：管理员可能在
// 执行途中取消任务（Cancel 会写 finished_at），此后执行器的任何上报都不该再改
// 这一行 —— 否则"已取消"的任务会被执行器自己改回 success。
func (s *Service) Advance(ctx context.Context, id uint64, status, step string, progress int16, message string) error {
	updates := map[string]any{
		"status":   status,
		"step":     step,
		"progress": progress,
		// 每推进一步都算一次心跳：心跳 goroutine 若因断连连续失败，
		// 进度在走而心跳不动，任务会在 90s 后被判失联并拒绝后续写入。
		"last_heartbeat_at": time.Now(),
		"step_at":           time.Now(),
	}
	if message != "" {
		updates["message"] = clipMessage(message)
	}
	return s.writeJob(ctx, id, updates)
}

// ErrFenced 由执行器侧写入返回：CAS 没命中，说明这行已经被别人落了终态。
var ErrFenced = errors.New("releaseupdate: 任务已被判定为终态，本次写入被拒绝")

// writeJob 是执行器侧全部写入的**唯一出口**：带 CAS，并检查命中行数。
//
// 为什么必须看 RowsAffected：CAS 谓词是 `finished_at IS NULL`，而 Sweep 也会写终态。
// Sweep 先落终态时，执行器的 UPDATE 命中 0 行、err 为 nil —— 调用方以为写成功了，
// 于是继续做镜像回收与自升级，库里却留下"中断"。这是"库与机器不一致"的唯一来源。
func (s *Service) writeJob(ctx context.Context, id uint64, updates any) error {
	res := s.gdb.WithContext(ctx).Model(&model.ReleaseUpdateJob{}).
		Where("id = ? AND finished_at IS NULL", id).
		Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrFenced
	}
	return nil
}

// SetRollbackPoint 在**任何破坏性动作之前**写下回退点。
//
// ref 的编码由 FormatFileRef / FormatImageRef 唯一决定，本函数只负责落库：
// 三个字段（ref/kind/epoch）是同一次判定的三个面，分开写会出现
// "有 ref 没 kind"这种回滚时无法解释的状态。
func (s *Service) SetRollbackPoint(ctx context.Context, id uint64, ref, kind, epochBefore string) error {
	return s.writeJob(ctx, id, map[string]any{
		"rollback_ref":      ref,
		"rollback_kind":     kind,
		"data_epoch_before": epochBefore,
		"rollback_result":   "",
		"last_heartbeat_at": time.Now(),
	})
}

// MarkStaged 是 prepare 的终点：包已就绪、等人点重启。
//
// 不写 finished_at —— 它不是终态。"最近一次结果"不该被一条未应用的暂存顶掉，
// 而唯一索引又需要它继续占着那个位（同一时刻只允许一个待应用的包）。
func (s *Service) MarkStaged(ctx context.Context, id uint64, image string) error {
	return s.writeJob(ctx, id, map[string]any{
		"status":            StatusStaged,
		"step":              "staged",
		"progress":          ProgDone,
		"message":           "更新包已就绪，等待重启",
		"staged_at":         time.Now(),
		"step_at":           time.Now(),
		"staged_image":      image,
		"failure_code":      "",
		"last_heartbeat_at": time.Now(),
	})
}

// FinishInput 是一次收尾要写的全部事实。
//
// 用结构体而不是 8 个位置参数：调用点有五六处（成功/失败/回滚成功/回滚失败/
// 转人工），位置参数会让 `Finish(ctx, id, "", "", "switch_failed", ...)` 变成
// 一份只有作者本人能读懂的调用。
type FinishInput struct {
	Status string // 终态：success / failed / rolled_back / manual_required / cancelled
	Step   string
	Code   string // failure_code；空串表示清空
	// Message 是给人看的一句话（写入前会被压缩成单行并截断）。
	Message string
	// Detail 是失败现场（命令输出 + 容器/健康快照）。成功时为空；
	// 写入前统一脱敏并截断，避免诊断面板成为泄密面。
	Detail string
	// RollbackResult 是 ok / failed / skipped；只有真回滚过才写。
	RollbackResult string
	// Ref 覆盖回退点（本地在切换前重写一次，因为 Capture 时还不知道 commit）。
	Ref             string
	Kind            string
	DataEpochBefore string
	DataEpochAfter  string
	BackupPath      string
}

// Finish 把任务落到终态。
//
// 只在 executed 时清错：finished_at 是终态标记，剩下的上报一律被 CAS 挡掉。
func (s *Service) Finish(ctx context.Context, id uint64, in FinishInput) error {
	updates := map[string]any{
		"status":       in.Status,
		"step":         in.Step,
		"progress":     ProgDone,
		"failure_code": in.Code,
		"finished_at":  time.Now(),
		"step_at":      time.Now(),
	}
	if in.Message != "" {
		updates["message"] = clipMessage(in.Message)
	}
	if in.Detail != "" {
		updates["failure_detail"] = ClipDetail(RedactSecrets(in.Detail), 16000)
	}
	setIf := func(col, v string) {
		if v != "" {
			updates[col] = v
		}
	}
	setIf("rollback_result", in.RollbackResult)
	setIf("rollback_ref", in.Ref)
	setIf("rollback_kind", in.Kind)
	setIf("data_epoch_before", in.DataEpochBefore)
	setIf("data_epoch_after", in.DataEpochAfter)
	setIf("backup_path", in.BackupPath)

	return s.writeJob(ctx, id, updates)
}

// ---- 执行器心跳（release_agent_state） ----

// AgentState 是一次节点心跳的内容。
type AgentState struct {
	Executor string
	Host     string
	// Version 是协议版本（AgentModeVersion）；BuildVersion 是二进制构建号。
	Version      string
	BuildVersion string
	RepoPath     string
	CurrentTag   string
}

// UpsertAgentState 写一条节点心跳（按 executor + host 唯一）。
//
// 为什么不用 `INSERT ... ON CONFLICT`：它的冲突目标必须有一个**现成的唯一索引**，
// 而 (executor, host) 上的部分唯一索引要等本版后端启动跑完迁移才有。执行器可能
// 先于它启动（旧后端 + 新执行器的窗口），那时 ON CONFLICT 会直接报 42P10。
// UPDATE → 无行则 INSERT → 撞唯一键再 UPDATE 一次，两种版本下都成立。
func (s *Service) UpsertAgentState(ctx context.Context, st AgentState) error {
	executor := NormalizeExecutor(st.Executor)
	now := time.Now()
	patch := map[string]any{
		"version":       st.Version,
		"build_version": st.BuildVersion,
		"repo_path":     st.RepoPath,
		"current_tag":   st.CurrentTag,
		"seen_at":       now,
	}
	db := s.gdb.WithContext(ctx)
	res := db.Model(&model.ReleaseAgentState{}).
		Where("executor = ? AND host = ?", executor, st.Host).
		Updates(patch)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected > 0 {
		return nil
	}
	// 首次见到的节点：id 用 max+1（列是 int16，一台机器一行，不会溢出）。
	const ins = `
INSERT INTO release_agent_state (id, executor, host, version, build_version, repo_path, current_tag, seen_at)
SELECT COALESCE(MAX(id), 0) + 1, ?, ?, ?, ?, ?, ?, ?
  FROM release_agent_state`
	err := db.Exec(ins, executor, st.Host, st.Version, st.BuildVersion, st.RepoPath, st.CurrentTag, now).Error
	if err == nil {
		return nil
	}
	// 并发插入撞了主键：另一台机器也在同一瞬间首次上报，退回一次 UPDATE 即可。
	return db.Model(&model.ReleaseAgentState{}).
		Where("executor = ? AND host = ?", executor, st.Host).
		Updates(patch).Error
}

// AgentStateOf 取某一台机器的心跳；没有时返回 (nil, nil)。
//
// host 为空时取该种类的**最新一条**：生产后端跑在容器里，`os.Hostname()` 是容器 ID，
// 拿它跟宿主机名比对永远不会相等。旧实现按 host 精确匹配，症状是生产环境
// 永久显示"更新器离线"、点了更新一定超时。
func (s *Service) AgentStateOf(ctx context.Context, executor, host string) (*model.ReleaseAgentState, error) {
	q := s.gdb.WithContext(ctx).Where("executor = ?", NormalizeExecutor(executor))
	if host != "" {
		q = q.Where("host = ?", host)
	}
	var row model.ReleaseAgentState
	err := q.Order("seen_at DESC").Limit(1).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// AgentStates 列出全部心跳（管理台展示"哪些机器装了更新程序"）。
func (s *Service) AgentStates(ctx context.Context) ([]model.ReleaseAgentState, error) {
	var rows []model.ReleaseAgentState
	err := s.gdb.WithContext(ctx).Order("seen_at DESC").Find(&rows).Error
	return rows, err
}

// ExecutorForEnv 把运行环境映射成执行器种类。
//
// 本地开发环境用 dev 执行器（go build + 进程替换），其余一律 agent（Docker）。
// 这条映射是"提交时该投给谁"的唯一判据 —— 不按有没有 docker 推断，
// 因为开发机上很可能也装着 Docker，而那条链路的产物完全不同。
func ExecutorForEnv(env string) string {
	if strings.EqualFold(strings.TrimSpace(env), "dev") {
		return ExecutorDev
	}
	return ExecutorAgent
}

// clipMessage 把一句话压成"能直接显示在弹窗里"的形状。
//
// 换行必须去掉：前端把它塞进表格单元格与 toast，带了换行会让整行高度错乱；
// 截断按 rune 而不是 byte，否则中文会在半个字符处被切开变成乱码。
func clipMessage(s string) string {
	s = strings.TrimSpace(s)
	s = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(s)
	const max = 160
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// ClipDetail 按 rune 截断失败详情（保留换行，供前端 <pre> 展示）。
// 单一实现：服务端写库与控制器响应共用，避免两套截断规则。
func ClipDetail(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes]) + "\n…（已截断）"
}

// 连接串与键值形式的敏感信息。只做"够用"的替换：
// 失败详情来自子进程输出，最常见的是 DSN 口令与 env 键值。
var (
	dsnCredRe = regexp.MustCompile(`(://[^:/@\s]+:)[^@\s]+(@)`)
	// 覆盖 password/passwd/pwd 以及带前缀的键（POSTGRES_PASSWORD / REDIS_PASSWORD / DB_PASSWORD…）。
	secretKVRe = regexp.MustCompile(
		`(?i)\b([a-z0-9_]*(?:password|passwd|pwd)|app_encryption_key)\s*=\s*[^\s"'\\]+`)
)

// RedactSecrets 在写入/落日志前抹掉口令类信息。
//
// 导出是为了让执行器在"采集失败现场"时就能先脱敏一次：
// 终态写入被拒（ErrFenced）时详情会直接进 journal，那条路径不经过 Finish。
func RedactSecrets(s string) string {
	s = dsnCredRe.ReplaceAllString(s, "${1}***${2}")
	return secretKVRe.ReplaceAllString(s, "${1}=***")
}
