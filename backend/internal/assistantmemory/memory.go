// Package assistantmemory 是画布助手长期记忆的服务端用户级存储。
//
// 唯一真相：每个用户在 `user_data` 的 `assistant.memory` 命名空间（key=default）里一份
// Markdown 文档；撤销槽 `undo` 只保存“上次自动记忆”，不参与提示注入。
// 契约：revision 是内容 sha256（CAS 基线）；超长/冲突/无撤销均返回明确业务错误。
package assistantmemory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/userdata"
)

const (
	// Namespace 是用户数据命名空间（白名单见 shared namespaces.json 生成物）。
	Namespace = "assistant.memory"
	// Key 是固定条目键。
	Key = userdata.DefaultItemKey
	// MaxChars 与共享常量 ASSISTANT_MEMORY_MAX_CHARS 一致。
	MaxChars = 20000
)

// Document 是对外契约（与 shared AssistantMemoryDocument 一致）。
type Document struct {
	Content       string `json:"content"`
	Revision      string `json:"revision"`
	UndoAvailable bool   `json:"undoAvailable"`
}

type storedValue struct {
	Content string  `json:"content"`
	Undo    *string `json:"undo,omitempty"`
}

// RevisionOf 返回内容 sha256（16 进制小写）。
func RevisionOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func stripBOM(content string) string {
	return strings.TrimPrefix(content, "\uFEFF")
}

func marshalStored(value storedValue) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// 不转义 <>&：避免 20k 字符的 Markdown 因 HTML 转义膨胀超过行上限。
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimSpace(buf.Bytes())), nil
}

func load(ctx context.Context, userID uint64) (storedValue, int64, bool, error) {
	item, err := userdata.GetItem(ctx, userID, 0, Namespace, Key)
	if err != nil {
		return storedValue{}, 0, false, err
	}
	if item == nil {
		return storedValue{}, 0, false, nil
	}
	var value storedValue
	if len(item.Value) > 0 {
		// 行内容损坏按空记忆处理，不阻断正常读写；下次保存会覆盖为合法值。
		if json.Unmarshal(item.Value, &value) != nil {
			value = storedValue{}
		}
	}
	return value, item.Revision, true, nil
}

// Read 返回用户当前记忆文档（无记录时为空文档）。
func Read(ctx context.Context, userID uint64) (Document, error) {
	current, _, _, err := load(ctx, userID)
	if err != nil {
		return Document{}, err
	}
	return Document{
		Content:       current.Content,
		Revision:      RevisionOf(current.Content),
		UndoAvailable: current.Undo != nil,
	}, nil
}

// Save 以 revision CAS 保存记忆；keepUndo 为 true 时把旧内容写入撤销槽（自动提炼用）。
func Save(ctx context.Context, userID uint64, content, revision string, keepUndo bool) (Document, error) {
	content = stripBOM(content)
	if utf8.RuneCountInString(content) > MaxChars {
		return Document{}, errs.AssistantMemoryTooLarge
	}
	_, err := userdata.MutateItem(ctx, userID, 0, Namespace, Key,
		func(current json.RawMessage, exists bool) (json.RawMessage, error) {
			var value storedValue
			if exists && len(current) > 0 {
				if json.Unmarshal(current, &value) != nil {
					value = storedValue{}
				}
			}
			if RevisionOf(value.Content) != revision {
				return nil, errs.AssistantMemoryConflict
			}
			next := storedValue{Content: content}
			if keepUndo {
				previous := value.Content
				next.Undo = &previous
			}
			return marshalStored(next)
		})
	if err != nil {
		return Document{}, err
	}
	return Document{
		Content:       content,
		Revision:      RevisionOf(content),
		UndoAvailable: keepUndo,
	}, nil
}

// Undo 把记忆恢复为上次自动记忆并清空撤销槽（revision CAS）。
func Undo(ctx context.Context, userID uint64, revision string) (Document, error) {
	var restored string
	_, err := userdata.MutateItem(ctx, userID, 0, Namespace, Key,
		func(current json.RawMessage, exists bool) (json.RawMessage, error) {
			var value storedValue
			if exists && len(current) > 0 {
				if json.Unmarshal(current, &value) != nil {
					value = storedValue{}
				}
			}
			if RevisionOf(value.Content) != revision {
				return nil, errs.AssistantMemoryConflict
			}
			if value.Undo == nil || !exists {
				return nil, errs.AssistantMemoryUndoUnavailable
			}
			restored = stripBOM(*value.Undo)
			return marshalStored(storedValue{Content: restored})
		})
	if err != nil {
		return Document{}, err
	}
	return Document{
		Content:       restored,
		Revision:      RevisionOf(restored),
		UndoAvailable: false,
	}, nil
}
