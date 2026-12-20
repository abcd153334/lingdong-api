package canvasapi

import (
	"gorm.io/gorm"
)

// teamMeta 是项目列表/详情展示所需的团队成员摘要（一次批量查询，避免 N+1）。
type teamMeta struct {
	Role        string
	OwnerID     uint64
	OwnerName   string
	MemberCount int
}

// loadTeamMetaForProjects 批量查询成员角色 / owner / 成员数。
//
// 只按 project_id 查询，成员角色以 project_members 为唯一真相。
func loadTeamMetaForProjects(gdb *gorm.DB, uid uint64, projectIDs []string) map[string]teamMeta {
	out := make(map[string]teamMeta, len(projectIDs))
	if gdb == nil || len(projectIDs) == 0 {
		return out
	}
	for _, id := range projectIDs {
		out[id] = teamMeta{}
	}
	// 当前用户在各项目的角色。
	type roleRow struct {
		ProjectID string
		Role      string
	}
	var roles []roleRow
	if err := gdb.Raw(
		`SELECT project_id, role FROM project_members WHERE user_id = ? AND project_id IN ?`,
		uid, projectIDs,
	).Scan(&roles).Error; err == nil {
		for _, r := range roles {
			m := out[r.ProjectID]
			m.Role = r.Role
			out[r.ProjectID] = m
		}
	}
	// 每个项目的 owner（部分唯一索引保证至多一条）。
	type ownerRow struct {
		ProjectID string
		UserID    uint64
		Username  string
	}
	var owners []ownerRow
	if err := gdb.Raw(
		`SELECT pm.project_id, pm.user_id, COALESCE(u.username, '') AS username
		 FROM project_members pm LEFT JOIN users u ON u.id = pm.user_id
		 WHERE pm.role = ? AND pm.project_id IN ?`,
		"owner", projectIDs,
	).Scan(&owners).Error; err == nil {
		for _, o := range owners {
			m := out[o.ProjectID]
			m.OwnerID = o.UserID
			m.OwnerName = o.Username
			out[o.ProjectID] = m
		}
	}
	// 成员数。
	type countRow struct {
		ProjectID string
		Cnt       int
	}
	var counts []countRow
	if err := gdb.Raw(
		`SELECT project_id, COUNT(*) AS cnt FROM project_members WHERE project_id IN ? GROUP BY project_id`,
		projectIDs,
	).Scan(&counts).Error; err == nil {
		for _, c := range counts {
			m := out[c.ProjectID]
			m.MemberCount = c.Cnt
			out[c.ProjectID] = m
		}
	}
	return out
}
