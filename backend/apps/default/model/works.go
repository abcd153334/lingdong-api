package model

import "time"

// 作品状态。库内是 smallint，对外一律字符串（映射只在 service/works.go 一处）。
const (
	WorkStatusDraft    = 0
	WorkStatusPending  = 1
	WorkStatusApproved = 2
	WorkStatusRejected = 3
	WorkStatusOffline  = 4
)

// 作品资产种类。
const (
	WorkAssetCover   = "cover"
	WorkAssetVideo   = "video"
	WorkAssetProject = "project"
)

// Work 是用户分享的画布作品。
//
// 作品按应用归属（app_id）；public 标识就是 ID（ULID），不再额外存一列，
// 避免「同一实体两个身份」迟早对不上。
type Work struct {
	ID             string     `gorm:"size:26;primaryKey"`
	AppID          uint64     `gorm:"not null"`
	UserID         uint64     `gorm:"not null"`
	Title          string     `gorm:"size:80;not null"`
	Description    string     `gorm:"size:500;not null;default:''"`
	CategoryID     string     `gorm:"size:32;not null"`
	Status         int        `gorm:"not null;default:0"`
	RejectReason   string     `gorm:"size:500;not null;default:''"`
	LicenseVersion string     `gorm:"size:32;not null;default:''"`
	AgreedAt       *time.Time `gorm:"type:timestamptz"`
	ProjectName    string     `gorm:"size:200;not null;default:''"`
	SchemaVersion  int        `gorm:"not null;default:0"`
	ProjectSHA256  string     `gorm:"size:64;not null;default:''"`
	CloneCount     int64      `gorm:"not null;default:0"`
	SubmittedAt    *time.Time `gorm:"type:timestamptz"`
	PublishedAt    *time.Time `gorm:"type:timestamptz"`
	ReviewedBy     uint64     `gorm:"not null;default:0"`
	ReviewedAt     *time.Time `gorm:"type:timestamptz"`
	CreatedAt      time.Time  `gorm:"type:timestamptz"`
	UpdatedAt      time.Time  `gorm:"type:timestamptz"`
}

func (Work) TableName() string { return "app_default_works" }

// WorkAsset 是作品的一个可下载对象；同一作品同一 kind 只保留一行。
type WorkAsset struct {
	ID             string    `gorm:"size:26;primaryKey"`
	WorkID         string    `gorm:"column:work_id;size:26;not null"`
	Kind           string    `gorm:"size:16;not null"`
	StorageBackend string    `gorm:"size:32;not null;default:''"`
	StorageBucket  string    `gorm:"size:128;not null;default:''"`
	StorageKey     string    `gorm:"size:255;not null"`
	Filename       string    `gorm:"size:255;not null;default:''"`
	SafeName       string    `gorm:"size:255;not null;default:''"`
	SizeBytes      int64     `gorm:"not null;default:0"`
	ContentType    string    `gorm:"size:128;not null;default:''"`
	SHA256         string    `gorm:"size:64;not null;default:''"`
	CreatedAt      time.Time `gorm:"type:timestamptz"`
}

func (WorkAsset) TableName() string { return "app_default_work_assets" }
