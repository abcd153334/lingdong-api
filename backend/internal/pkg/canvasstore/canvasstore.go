// Package canvasstore 是画布用户级智能体文件的唯一路径定义与读写入口。
//
// 为什么独立：智能体文件既由 canvasapi 的 CRUD 读写，也由插件安装服务在
// “市场智能体包物化”时写入。路径与安全校验只能有一份，否则两边对
// `_agents/<id>.json` 的合法字符集/根目录会漂移。
package canvasstore

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"lingdong-api/internal/conf"
)

// ErrInvalidID 表示智能体 id 含非法字符（会被拒绝，不会拼进路径）。
var ErrInvalidID = errors.New("canvasstore: invalid agent id")

// AgentDir 返回某用户的智能体目录：`<STORAGE_DIR>/canvas/<uid>/_agents`。
func AgentDir(userID uint64) string {
	return filepath.Join(conf.EnvConfig().StorageDir, "canvas",
		strconv.FormatUint(userID, 10), "_agents")
}

// ValidAgentID 报告 id 是否可安全落盘，与共享契约 AGENT_ID_RE 一致。
func ValidAgentID(id string) bool {
	clean := strings.TrimSpace(id)
	if clean == "" || len(clean) > 64 {
		return false
	}
	for index, r := range clean {
		safe := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r == '-' && index > 0)
		if !safe {
			return false
		}
	}
	return true
}

// AgentPath 返回 `_agents/<id>.json` 的绝对路径。
func AgentPath(userID uint64, id string) (string, error) {
	clean := strings.TrimSpace(id)
	if !ValidAgentID(clean) {
		return "", ErrInvalidID
	}
	return filepath.Join(AgentDir(userID), clean+".json"), nil
}

// ListAgents 返回用户全部智能体 JSON（按文件名排序；不存在返回空）。
func ListAgents(userID uint64) ([][]byte, error) {
	return listJSONDir(AgentDir(userID))
}

func listJSONDir(dir string) ([][]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([][]byte, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
		if readErr != nil {
			continue
		}
		out = append(out, raw)
	}
	return out, nil
}

// ReadAgent 读取单个智能体 JSON。
func ReadAgent(userID uint64, id string) ([]byte, error) {
	path, err := AgentPath(userID, id)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// WriteAgent 原子写入智能体 JSON（唯一临时名 + rename，避免并发写共用 `.part` 竞态）。
func WriteAgent(userID uint64, id string, body []byte) error {
	path, err := AgentPath(userID, id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".part-" + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return err
	}
	var renameErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := os.Rename(tmp, path); err == nil {
			return nil
		} else {
			renameErr = err
		}
		// Windows 上目标被短时占用会让 rename 失败：短暂重试。
		time.Sleep(time.Duration(attempt+1) * 10 * time.Millisecond)
	}
	_ = os.Remove(tmp)
	return renameErr
}

// RemoveAgent 删除智能体 JSON；不存在视为成功。
func RemoveAgent(userID uint64, id string) error {
	path, err := AgentPath(userID, id)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
