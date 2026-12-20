package canvasapi

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 本地模型安装的进度状态（进程内，不落库）。
//
// 三条边界：
//  1. 闭包内全部模型键**一次性原子占用**：任一被占就整体拒绝，避免两个任务同时下载同一依赖把权重写坏；
//  2. 全局最多 localModelInstallConcurrency 个任务：权重下载吃带宽与磁盘 IO，不能无限并发；
//  3. 状态只在进程内：后端重启或多副本时条目消失，管理台据此回到「未安装」，不缓存忙碌态。

const (
	// localModelInstallConcurrency 是同时运行的安装任务上限。
	localModelInstallConcurrency = 2
	// localModelInstallStateTTL 是失败条目与残留临时文件的保留时长。
	localModelInstallStateTTL = time.Hour
	// localModelProgressInterval 是进度写入状态的节流间隔（UI 1s 采样，最坏约 1.5s 可见）。
	localModelProgressInterval = 500 * time.Millisecond
)

// 安装阶段：下载 → 校验；失败单独一个终态。
const (
	localModelPhaseDownloading = "downloading"
	localModelPhaseVerifying   = "verifying"
	localModelPhaseFailed      = "failed"
)

// errLocalModelInstalling 表示目标模型（或其依赖）正被另一个安装任务占用。
var errLocalModelInstalling = errors.New("canvas: 本地模型正在安装，请稍后再试")

// localModelInstallState 是一条安装任务的进度（按 `appID:目标模型ID` 存放）。
type localModelInstallState struct {
	ModelID  string   `json:"modelId"`
	ModelIDs []string `json:"modelIds"`
	Current  string   `json:"current,omitempty"`
	Phase    string   `json:"phase"`
	Received int64    `json:"received"`
	Total    int64    `json:"total"`
	SourceID string   `json:"sourceId,omitempty"`
	Error    string   `json:"error,omitempty"`
	// UpdatedAt 只用于服务端惰性清理，不下发前端。
	UpdatedAt time.Time `json:"-"`
	// busyKeys 是本任务占用的模型键，结束时一次性释放。
	busyKeys []string
}

var (
	installStateMu sync.Mutex
	installStates  = map[string]*localModelInstallState{}
	installBusy    = map[string]struct{}{}
	installTasks   atomic.Int32
)

func localModelInstallKey(appID uint64, modelID string) string {
	return fmt.Sprintf("%d:%s", appID, modelID)
}

// tryBeginLocalModelInstall 原子占用闭包内全部模型键并登记进度；任一被占或已达全局上限则整体拒绝。
func tryBeginLocalModelInstall(appID uint64, targetID string, modelIDs []string) error {
	installStateMu.Lock()
	defer installStateMu.Unlock()
	keys := make([]string, 0, len(modelIDs))
	for _, id := range modelIDs {
		key := localModelInstallKey(appID, id)
		if _, busy := installBusy[key]; busy {
			return errLocalModelInstalling
		}
		keys = append(keys, key)
	}
	if installTasks.Load() >= localModelInstallConcurrency {
		return errLocalModelInstalling
	}
	for _, key := range keys {
		installBusy[key] = struct{}{}
	}
	installTasks.Add(1)
	installStates[localModelInstallKey(appID, targetID)] = &localModelInstallState{
		ModelID:   targetID,
		ModelIDs:  append([]string(nil), modelIDs...),
		Phase:     localModelPhaseDownloading,
		UpdatedAt: time.Now(),
		busyKeys:  keys,
	}
	return nil
}

// updateLocalModelInstall 改写进度（条目已结束时静默忽略）。
func updateLocalModelInstall(key string, update func(state *localModelInstallState)) {
	installStateMu.Lock()
	defer installStateMu.Unlock()
	state, ok := installStates[key]
	if !ok {
		return
	}
	update(state)
	state.UpdatedAt = time.Now()
}

// finishLocalModelInstall 结束任务：释放占用的模型键；成功即删条目，失败保留原因供管理台展示与重试。
func finishLocalModelInstall(key string, err error) {
	installStateMu.Lock()
	defer installStateMu.Unlock()
	state, ok := installStates[key]
	if !ok {
		return
	}
	for _, busy := range state.busyKeys {
		delete(installBusy, busy)
	}
	installTasks.Add(-1)
	if err == nil {
		delete(installStates, key)
		return
	}
	state.Phase = localModelPhaseFailed
	state.Error = err.Error()
	state.UpdatedAt = time.Now()
}

// holdLocalModel 占用单个模型键（上传 / 卸载 / 启停用）：返回释放函数，已被占用则返回 errLocalModelInstalling。
//
// 安装任务的闭包键与这里的单键共用同一张占用表，所以「安装中改权重」与「上传中装模型」互相 409。
func holdLocalModel(appID uint64, modelID string) (func(), error) {
	key := localModelInstallKey(appID, modelID)
	installStateMu.Lock()
	defer installStateMu.Unlock()
	if _, busy := installBusy[key]; busy {
		return nil, errLocalModelInstalling
	}
	installBusy[key] = struct{}{}
	return func() {
		installStateMu.Lock()
		defer installStateMu.Unlock()
		delete(installBusy, key)
	}, nil
}

// localModelInstalls 该应用的安装进度（顺带惰性清理超过保留期的失败条目）。
func localModelInstalls(appID uint64) []localModelInstallState {
	installStateMu.Lock()
	defer installStateMu.Unlock()
	prefix := fmt.Sprintf("%d:", appID)
	cutoff := time.Now().Add(-localModelInstallStateTTL)
	out := make([]localModelInstallState, 0, len(installStates))
	for key, state := range installStates {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		if state.Phase == localModelPhaseFailed && state.UpdatedAt.Before(cutoff) {
			delete(installStates, key)
			continue
		}
		out = append(out, *state)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ModelID < out[j].ModelID })
	return out
}
