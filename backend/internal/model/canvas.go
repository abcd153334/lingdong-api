package model

import "time"

// CanvasProject 是**云端画布项目**的元数据（唯一写入点）。
//
// 与桌面本地项目的边界（改之前先读）：
//   - 本地项目：真相是本地 `project.json`，不进这张表；
//   - 云端项目：真相是这张表（名称/设置/状态/revision）+ 协作文档/路径索引/blob，
//     桌面加载为**云缓存**（`<userData>/cloud-projects/<id>`），不是第二个项目。
//
// 项目归属与权限唯一真相是 `project_members`（owner 由唯一成员记录派生）。
type CanvasProject struct {
	// ID 是 26 位 ULID（与 longterm_files 同风格，按时间有序）。
	ID string `gorm:"size:26;primaryKey"`
	// AppID 是接入应用归属：管理台按应用隔离项目列表。
	AppID uint64 `gorm:"not null;default:0"`
	Name  string `gorm:"size:120;not null"`
	// CoverBlobID 是项目封面的不可变 blob。
	CoverBlobID string `gorm:"size:64;not null;default:''"`
	// MemberGenerationEnabled：成员是否允许发起生成任务（默认关闭，Owner 在团队页签开启）。
	MemberGenerationEnabled bool `gorm:"not null;default:false"`
	// MemberGenerationPolicy 存储成员生成策略（允许角色/周期限额/项目总额等 JSON）。
	MemberGenerationPolicy JSON `gorm:"type:jsonb;not null;default:'{}'"`
	// Settings 是画布设置（模型/生成参数/UI 偏好）的唯一真相；
	// 服务端据此生成 `project.json` 作为画布/缓存的**物化投影**。
	Settings JSON `gorm:"type:jsonb;not null;default:'{}'"`
	// Status：1 启用 / 2 停用（管理台停用后禁止打开/生成，数据保留）。
	Status int16 `gorm:"not null;default:1"`
	// Revision 是**项目级**内容版本：任何路径/输出/封面变更递增一次。
	Revision     int64      `gorm:"not null;default:0"`
	LastOpenedAt *time.Time `gorm:"type:timestamptz"`
	CreatedAt    time.Time  `gorm:"type:timestamptz;not null"`
	UpdatedAt    time.Time  `gorm:"type:timestamptz;not null"`
}

func (CanvasProject) TableName() string { return "canvas_projects" }

// 项目状态枚举。
const (
	CanvasProjectStatusEnabled  int16 = 1
	CanvasProjectStatusDisabled int16 = 2
)
