// Package docengine 封装纯 Go 的 Yjs 兼容文档引擎。
//
// 客户端继续使用官方 JS yjs；服务端通过 github.com/reearth/ygo 读写同一份
// V1 二进制更新（wire 兼容由 ygo 的跨语言一致性套件保证，本包再做一层
// 黄金夹具回归，防止依赖升级破坏协议）。
//
// 约定：
//   - Snapshot 返回的是「完整状态的 V1 update」，可直接传给 Load(snapshot, nil)；
//   - ApplyUpdate 只接受单条 V1 update，超限/非法直接拒绝；
//   - 所有方法串行执行（内部互斥），一个 Engine 只属于一个 Room Actor 使用，
//     不允许跨协程并发调用后再共享可变状态。
package docengine

import (
	"errors"
	"fmt"
	"sync"

	"github.com/reearth/ygo/crdt"
)

// DefaultMaxUpdateBytes 是单帧文档更新的大小上限（与总方案 §5.4 一致）。
const DefaultMaxUpdateBytes = 512 * 1024

var (
	ErrUpdateTooLarge     = errors.New("docengine: update too large")
	ErrEmptyUpdate        = errors.New("docengine: empty update")
	ErrInvalidUpdate      = errors.New("docengine: invalid update")
	ErrInvalidStateVector = errors.New("docengine: invalid state vector")
	ErrEngineDestroyed    = errors.New("docengine: engine destroyed")
)

// DocumentEngine 是服务端文档引擎的唯一抽象。
//
// 任何 Room、导出物化器都只依赖本接口；更换底层实现不需要改调用方。
type DocumentEngine interface {
	// Load 用快照（完整 V1 update，可为空）与快照之后的有序增量重建文档。
	Load(snapshot []byte, updates [][]byte) error
	// ApplyUpdate 应用一条客户端增量并返回规范化后的新增量；
	// 重复或空变更返回 nil, nil。失败时返回 ErrInvalidUpdate，调用方应丢弃
	// 当前 Engine 并从快照+增量重建（ygo 的失败应用可能留下部分集成项）。
	ApplyUpdate(update []byte) (newUpdates []byte, err error)
	// EncodeStateVector 返回当前状态向量（Yjs V1 编码）。
	EncodeStateVector() []byte
	// EncodeDiff 返回相对 stateVector 缺失的增量；空向量表示整份状态。
	EncodeDiff(stateVector []byte) ([]byte, error)
	// Snapshot 返回完整状态的 V1 update，可用于持久化快照与导出。
	Snapshot() []byte
	Destroy()
}

// YgoEngine 是基于 reearth/ygo 的 DocumentEngine 实现。
type YgoEngine struct {
	mu             sync.Mutex
	doc            *crdt.Doc
	maxUpdateBytes int
	destroyed      bool
}

// NewYgoEngine 创建空文档引擎。maxUpdateBytes <= 0 时使用 DefaultMaxUpdateBytes。
func NewYgoEngine(maxUpdateBytes int) *YgoEngine {
	if maxUpdateBytes <= 0 {
		maxUpdateBytes = DefaultMaxUpdateBytes
	}
	return &YgoEngine{
		doc:            crdt.New(),
		maxUpdateBytes: maxUpdateBytes,
	}
}

func (e *YgoEngine) ensureAlive() error {
	if e.destroyed {
		return ErrEngineDestroyed
	}
	return nil
}

// Load 实现 DocumentEngine。
func (e *YgoEngine) Load(snapshot []byte, updates [][]byte) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureAlive(); err != nil {
		return err
	}
	next := crdt.New()
	if len(snapshot) > 0 {
		if len(snapshot) > e.maxUpdateBytes*16 {
			next.Destroy()
			return fmt.Errorf("%w: snapshot too large", ErrUpdateTooLarge)
		}
		if err := crdt.ApplyUpdateV1(next, snapshot, nil); err != nil {
			next.Destroy()
			return fmt.Errorf("%w: snapshot: %v", ErrInvalidUpdate, err)
		}
	}
	for _, u := range updates {
		if len(u) == 0 {
			continue
		}
		if len(u) > e.maxUpdateBytes {
			next.Destroy()
			return ErrUpdateTooLarge
		}
		if err := crdt.ApplyUpdateV1(next, u, nil); err != nil {
			next.Destroy()
			return fmt.Errorf("%w: update: %v", ErrInvalidUpdate, err)
		}
	}
	old := e.doc
	e.doc = next
	if old != nil {
		old.Destroy()
	}
	return nil
}

// ApplyUpdate 实现 DocumentEngine。
func (e *YgoEngine) ApplyUpdate(update []byte) ([]byte, error) {
	if len(update) == 0 {
		return nil, ErrEmptyUpdate
	}
	if len(update) > e.maxUpdateBytes {
		return nil, ErrUpdateTooLarge
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureAlive(); err != nil {
		return nil, err
	}
	prevSV := e.doc.StateVector()
	_, held, err := crdt.ApplyUpdateV1Held(e.doc, update, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidUpdate, err)
	}
	if held {
		return nil, nil
	}
	diff := crdt.EncodeStateAsUpdateV1(e.doc, prevSV)
	if len(diff) == 0 {
		return nil, nil
	}
	return diff, nil
}

// EncodeStateVector 实现 DocumentEngine。
func (e *YgoEngine) EncodeStateVector() []byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.destroyed || e.doc == nil {
		return nil
	}
	return crdt.EncodeStateVectorV1(e.doc)
}

// EncodeDiff 实现 DocumentEngine。
func (e *YgoEngine) EncodeDiff(stateVector []byte) ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureAlive(); err != nil {
		return nil, err
	}
	if len(stateVector) == 0 {
		return crdt.EncodeStateAsUpdateV1(e.doc, nil), nil
	}
	sv, err := crdt.DecodeStateVectorV1(stateVector)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidStateVector, err)
	}
	return crdt.EncodeStateAsUpdateV1(e.doc, sv), nil
}

// Snapshot 实现 DocumentEngine。
func (e *YgoEngine) Snapshot() []byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.destroyed || e.doc == nil {
		return nil
	}
	return crdt.EncodeStateAsUpdateV1(e.doc, nil)
}

// Destroy 实现 DocumentEngine。
func (e *YgoEngine) Destroy() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.destroyed {
		return
	}
	e.destroyed = true
	if e.doc != nil {
		e.doc.Destroy()
		e.doc = nil
	}
}

// MapJSON 返回指定根 Y.Map 的 JSON 表示（供测试/导出物化器只读使用）。
func (e *YgoEngine) MapJSON(name string) ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureAlive(); err != nil {
		return nil, err
	}
	return e.doc.GetMap(name).ToJSON()
}

// Text 返回指定根 Y.Text 的纯文本（供测试/导出物化器只读使用）。
func (e *YgoEngine) Text(name string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.destroyed || e.doc == nil {
		return ""
	}
	return e.doc.GetText(name).ToString()
}
