package canvasapi

import (
	"encoding/base64"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/realtime"
	"lingdong-api/internal/pkg/response"
)

// getProjectDocSnapshot GET /api/canvas/projects/:pid/doc/snapshot
//
// 返回项目 userDoc 的当前完整 Yjs V1 状态（base64）与 lastSeq，供初始加载、
// 离线缓存校准与导出物化器使用；全量覆盖写只能走 Room，本接口只读。
func getProjectDocSnapshot(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	state, seq, err := realtime.DefaultHub().RoomSnapshot(acc.Project.ID)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{
		"projectId": acc.Project.ID,
		"encoding":  "yjs-v1",
		"state":     base64.StdEncoding.EncodeToString(state),
		"lastSeq":   seq,
	})
}
