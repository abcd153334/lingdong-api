package realtime

import (
	"sync"
	"sync/atomic"
	"time"

	"lingdong-api/internal/collab/docengine"
)

// RoomManagerOptions 控制 Room 租约与快照策略。
type RoomManagerOptions struct {
	InstanceID     string
	Lease          time.Duration
	MaxUpdateBytes int
	// SnapshotEvery：累计多少条增量后生成一次快照（默认 100）。
	SnapshotEvery int64
	// SnapshotKeep：快照后保留最近多少条增量用于窗口重放（默认 200）。
	SnapshotKeep int64
	// IdleTTL：空闲 Room 的内存卸载阈值（默认 30 分钟；下次访问按需重载）。
	IdleTTL time.Duration
}

func (o RoomManagerOptions) withDefaults() RoomManagerOptions {
	if o.InstanceID == "" {
		o.InstanceID = "lingdong-api"
	}
	if o.Lease <= 0 {
		o.Lease = 5 * time.Minute
	}
	if o.MaxUpdateBytes <= 0 {
		o.MaxUpdateBytes = docengine.DefaultMaxUpdateBytes
	}
	if o.SnapshotEvery <= 0 {
		o.SnapshotEvery = 100
	}
	if o.SnapshotKeep <= 0 {
		o.SnapshotKeep = 200
	}
	if o.IdleTTL <= 0 {
		o.IdleTTL = 30 * time.Minute
	}
	return o
}

// RoomManager 负责按项目持有唯一 Room Actor（每项目单 goroutine 语义由 Room.mu 保证）。
type RoomManager struct {
	store RoomStore
	opts  RoomManagerOptions

	mu    sync.Mutex
	rooms map[string]*Room
}

func NewRoomManager(store RoomStore, opts RoomManagerOptions) *RoomManager {
	return &RoomManager{
		store: store,
		opts:  opts.withDefaults(),
		rooms: make(map[string]*Room),
	}
}

func (m *RoomManager) InstanceID() string { return m.opts.InstanceID }

// Get 获取（必要时加载）项目 Room。
func (m *RoomManager) Get(projectID string) (*Room, error) {
	m.mu.Lock()
	// 顺手卸载超过空闲阈值的 Room，避免长期运行内存常驻（下次访问自动重载）。
	var stale []*Room
	if m.opts.IdleTTL > 0 {
		cutoff := time.Now().Add(-m.opts.IdleTTL).UnixNano()
		for pid, r := range m.rooms {
			if pid == projectID {
				continue
			}
			if last := r.lastUsed.Load(); last > 0 && last < cutoff {
				delete(m.rooms, pid)
				stale = append(stale, r)
			}
		}
	}
	room, ok := m.rooms[projectID]
	if !ok {
		room = &Room{mgr: m, projectID: projectID}
		m.rooms[projectID] = room
	}
	m.mu.Unlock()
	// 锁外完成快照与销毁：避免 DB I/O 阻塞其它项目的 Get。
	for _, r := range stale {
		r.flushSnapshot()
		r.mu.Lock()
		if r.engine != nil {
			r.engine.Destroy()
			r.engine = nil
		}
		r.loaded = false
		r.mu.Unlock()
	}
	if err := room.ensureLoaded(); err != nil {
		m.mu.Lock()
		if cur, still := m.rooms[projectID]; still && cur == room {
			delete(m.rooms, projectID)
		}
		m.mu.Unlock()
		return nil, err
	}
	return room, nil
}

// SnapshotRead 只读装载项目文档的当前完整状态与最新 seq。
//
// 与 Get 的关键差异：不调用 Claim、不缓存 Room、不改变 collab_rooms 的 owner/epoch，
// 因此高频只读快照请求不会抢占 WS 宿主的文档房间所有权。
func (m *RoomManager) SnapshotRead(projectID string) ([]byte, int64, error) {
	snapshot, snapshotSeq, updates, err := m.store.Load(projectID)
	if err != nil {
		return nil, 0, err
	}
	raw := make([][]byte, 0, len(updates))
	lastSeq := snapshotSeq
	for _, u := range updates {
		raw = append(raw, u.Update)
		if u.Seq > lastSeq {
			lastSeq = u.Seq
		}
	}
	engine := docengine.NewYgoEngine(m.opts.MaxUpdateBytes)
	defer engine.Destroy()
	if err := engine.Load(snapshot, raw); err != nil {
		return nil, 0, err
	}
	return engine.Snapshot(), lastSeq, nil
}

// Unload 卸载空闲 Room（销毁内存引擎，下次访问重新加载）。
func (m *RoomManager) Unload(projectID string) {
	m.mu.Lock()
	room, ok := m.rooms[projectID]
	if ok {
		delete(m.rooms, projectID)
	}
	m.mu.Unlock()
	if ok {
		// 卸载前尽力补一次快照：避免下次访问重放大量增量。
		room.flushSnapshot()
		room.mu.Lock()
		if room.engine != nil {
			room.engine.Destroy()
			room.engine = nil
		}
		room.loaded = false
		room.mu.Unlock()
	}
}

// Room 是单个项目的文档 Room Actor。
type Room struct {
	mgr       *RoomManager
	projectID string

	mu          sync.Mutex
	engine      docengine.DocumentEngine
	loaded      bool
	epoch       int64
	lastSeq     int64
	snapshotSeq int64
	lastUsed    atomic.Int64
}

func (r *Room) ensureLoaded() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.loadLocked()
}

func (r *Room) loadLocked() error {
	if r.loaded {
		return nil
	}
	epoch, err := r.mgr.store.Claim(r.projectID, r.mgr.opts.InstanceID, r.mgr.opts.Lease)
	if err != nil {
		return err
	}
	snapshot, snapshotSeq, updates, err := r.mgr.store.Load(r.projectID)
	if err != nil {
		return err
	}
	raw := make([][]byte, 0, len(updates))
	lastSeq := snapshotSeq
	for _, u := range updates {
		raw = append(raw, u.Update)
		if u.Seq > lastSeq {
			lastSeq = u.Seq
		}
	}
	engine := docengine.NewYgoEngine(r.mgr.opts.MaxUpdateBytes)
	if err := engine.Load(snapshot, raw); err != nil {
		engine.Destroy()
		return err
	}
	r.engine = engine
	r.epoch = epoch
	r.lastSeq = lastSeq
	r.snapshotSeq = snapshotSeq
	r.loaded = true
	r.lastUsed.Store(time.Now().UnixNano())
	return nil
}

// reloadLocked 丢弃内存引擎并按持久化状态重建（用于应用/持久化失败后的回滚）。
func (r *Room) reloadLocked() {
	if r.engine != nil {
		r.engine.Destroy()
		r.engine = nil
	}
	r.loaded = false
	_ = r.loadLocked()
}

// Sync 返回相对客户端 stateVector 缺失的增量、服务端当前 stateVector 与最新 seq。
func (r *Room) Sync(stateVector []byte) (update []byte, serverSV []byte, seq int64, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastUsed.Store(time.Now().UnixNano())
	if err := r.loadLocked(); err != nil {
		return nil, nil, 0, err
	}
	diff, err := r.engine.EncodeDiff(stateVector)
	if err != nil {
		return nil, nil, 0, err
	}
	return diff, r.engine.EncodeStateVector(), r.lastSeq, nil
}

// ApplyUpdate 应用客户端增量并持久化；返回入库 seq 与规范化增量。
// 重复/无变化更新返回 delta=nil 且 seq=当前 lastSeq。
func (r *Room) ApplyUpdate(authorID uint64, update []byte) (seq int64, delta []byte, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastUsed.Store(time.Now().UnixNano())
	if err := r.loadLocked(); err != nil {
		return 0, nil, err
	}
	delta, err = r.engine.ApplyUpdate(update)
	if err != nil {
		// ygo 失败应用可能留下部分集成项：重载持久化状态确保内存不脏。
		r.reloadLocked()
		return 0, nil, err
	}
	if len(delta) == 0 {
		return r.lastSeq, nil, nil
	}
	seq, err = r.mgr.store.AppendUpdate(r.projectID, r.mgr.opts.InstanceID, r.epoch, authorID, delta, r.mgr.opts.Lease)
	if err != nil {
		// 持久化失败（含被 fencing）：丢弃内存前进量，按持久化状态重建。
		r.reloadLocked()
		return 0, nil, err
	}
	r.lastSeq = seq
	if seq-r.snapshotSeq >= r.mgr.opts.SnapshotEvery {
		if state := r.engine.Snapshot(); len(state) > 0 {
			if _, snapErr := r.mgr.store.SaveSnapshot(r.projectID, r.mgr.opts.InstanceID, r.epoch, state, seq, r.mgr.opts.SnapshotKeep); snapErr == nil {
				r.snapshotSeq = seq
			}
		}
	}
	return seq, delta, nil
}

// SnapshotState 返回完整文档状态（V1 update），供导出物化器使用。
func (r *Room) SnapshotState() ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastUsed.Store(time.Now().UnixNano())
	if err := r.loadLocked(); err != nil {
		return nil, err
	}
	return r.engine.Snapshot(), nil
}

// SnapshotWithSeq 原子返回完整状态与对应 lastSeq（初始加载/离线缓存校准使用）。
func (r *Room) SnapshotWithSeq() ([]byte, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastUsed.Store(time.Now().UnixNano())
	if err := r.loadLocked(); err != nil {
		return nil, 0, err
	}
	return r.engine.Snapshot(), r.lastSeq, nil
}

// LastSeq 返回当前房间已知最新 seq。
func (r *Room) LastSeq() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastUsed.Store(time.Now().UnixNano())
	if err := r.loadLocked(); err != nil {
		return r.lastSeq
	}
	return r.lastSeq
}

// flushSnapshot 在卸载前把尚未快照的增量折叠为快照（尽力而为：失败不影响卸载）。
func (r *Room) flushSnapshot() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.loaded || r.engine == nil || r.lastSeq <= r.snapshotSeq {
		return
	}
	state := r.engine.Snapshot()
	if len(state) == 0 {
		return
	}
	if _, err := r.mgr.store.SaveSnapshot(r.projectID, r.mgr.opts.InstanceID, r.epoch, state, r.lastSeq, r.mgr.opts.SnapshotKeep); err == nil {
		r.snapshotSeq = r.lastSeq
	}
}
