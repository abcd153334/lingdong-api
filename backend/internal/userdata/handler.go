package userdata

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// Register 把用户数据接口挂到画布分组。
//
// 同一个 Register 会被 `/api/canvas`（Cookie+CSRF）与 `/api/canvas-desktop`
// （Bearer 会话票）各调用一次，因此两条凭证面自动获得同一份契约。
func Register(g *gin.RouterGroup) {
	g.GET("/user-data", list)
	g.PUT("/user-data", put)
}

type pullResponse struct {
	Revision  int64      `json:"revision"`
	Full      bool       `json:"full"`
	Items     []PullItem `json:"items"`
	NextSince int64      `json:"nextSince"`
}

// list GET /user-data?since=&limit= —— 增量拉取用户数据。
func list(c *gin.Context) {
	userID := c.GetUint64("user_id")
	since := parseSince(c.Query("since"))
	limit := MaxPageSize
	if raw := c.Query("limit"); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value > 0 {
			limit = value
		}
	}
	revision, full, items, nextSince, err := List(c.Request.Context(), userID, 0, since, limit)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, pullResponse{Revision: revision, Full: full, Items: items, NextSince: nextSince})
}

type putRequest struct {
	Items []PutItem `json:"items"`
}

type putResponse struct {
	Revision int64       `json:"revision"`
	Results  []PutResult `json:"results"`
}

// put PUT /user-data —— 批量写入（逐条 LWW，冲突不整单失败）。
func put(c *gin.Context) {
	userID := c.GetUint64("user_id")
	var req putRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	revision, results, err := Put(c.Request.Context(), userID, 0, req.Items)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, putResponse{Revision: revision, Results: results})
}

// failErr 把业务 Def 与内部错误分开，避免把 SQL 细节透给客户端。
func failErr(c *gin.Context, err error) {
	var def errs.Def
	if errors.As(err, &def) {
		response.FailDef(c, def)
		return
	}
	response.FailDef(c, errs.Internal)
}
