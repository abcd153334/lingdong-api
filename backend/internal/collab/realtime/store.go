package realtime

import (
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

var (
	ErrFenced       = errors.New("realtime: room owner fenced")
	ErrRoomNotFound = errors.New("realtime: room not found")
	ErrStoreUnavail = errors.New("realtime: room store unavailable")
	// ErrRoomBusy 表示其他实例正持有未过期租约；调用方应退避重试，禁止夺主。
	ErrRoomBusy = errs.CanvasRoomBusy
)

// RoomUpdate 是持久化的一条文档增量。
type RoomUpdate struct {
	Seq    int64
	Update []byte
}

// RoomStore 是 Room 持久化的抽象（生产用 Postgres，测试用内存实现）。
type RoomStore interface {
	Load(projectID string) (snapshot []byte, snapshotLastSeq int64, updates []RoomUpdate, err error)
	Claim(projectID, instanceID string, lease time.Duration) (epoch int64, err error)
	AppendUpdate(projectID, instanceID string, epoch int64, authorID uint64, update []byte, lease time.Duration) (seq int64, err error)
	SaveSnapshot(projectID, instanceID string, epoch int64, state []byte, lastSeq int64, keepWindow int64) (version int64, err error)
}

// PGRoomStore 是基于 Postgres 的唯一生产实现。
type PGRoomStore struct {
	DB *gorm.DB
}

func NewPGRoomStore(gdb *gorm.DB) *PGRoomStore { return &PGRoomStore{DB: gdb} }

// projectContentTouchInterval 文档实时增量刷新项目 modified 时间的节流窗口：
// 拖拽/连续输入会高频产生 Y.Doc 增量，节流后仍能及时反映内容修改，避免每次增量都写 project 行。
const projectContentTouchInterval = time.Second

// touchProjectContentUpdatedAtTx 在文档内容变化时刷新 canvas_projects.updated_at（内容修改时间）。
// 只写 updated_at：不触碰 revision、last_opened_at，也不触发投影/物化；1 秒内重复增量由条件更新跳过。
func touchProjectContentUpdatedAtTx(tx *gorm.DB, projectID string, now time.Time) error {
	return tx.Model(&model.CanvasProject{}).
		Where("id = ? AND updated_at < ?", projectID, now.Add(-projectContentTouchInterval)).
		UpdateColumn("updated_at", now).Error
}

// conn 返回可用连接：构造时未绑定则回落到全局 db.DB（单例延迟初始化场景）。
func (s *PGRoomStore) conn() *gorm.DB {
	if s != nil && s.DB != nil {
		return s.DB
	}
	return db.DB
}

func (s *PGRoomStore) Load(projectID string) ([]byte, int64, []RoomUpdate, error) {
	gdb := s.conn()
	if gdb == nil {
		return nil, 0, nil, ErrStoreUnavail
	}
	var snap model.DocSnapshot
	err := gdb.Where("project_id = ?", projectID).Order("version DESC").Limit(1).Take(&snap).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, 0, nil, err
	}
	var snapshot []byte
	var snapshotLastSeq int64
	if err == nil {
		snapshot = snap.State
		snapshotLastSeq = snap.LastSeq
	}
	var rows []model.DocUpdate
	if err := gdb.Where("project_id = ? AND seq > ?", projectID, snapshotLastSeq).
		Order("seq ASC").Find(&rows).Error; err != nil {
		return nil, 0, nil, err
	}
	updates := make([]RoomUpdate, 0, len(rows))
	for i := range rows {
		updates = append(updates, RoomUpdate{Seq: rows[i].Seq, Update: rows[i].Update})
	}
	return snapshot, snapshotLastSeq, updates, nil
}

func (s *PGRoomStore) Claim(projectID, instanceID string, lease time.Duration) (int64, error) {
	gdb := s.conn()
	if gdb == nil {
		return 0, ErrStoreUnavail
	}
	now := time.Now()
	until := now.Add(lease)
	var epoch int64
	err := gdb.Transaction(func(tx *gorm.DB) error {
		var room model.CollabRoom
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("project_id = ?", projectID).First(&room).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			epoch = 1
			return tx.Create(&model.CollabRoom{
				ProjectID: projectID, OwnerInstance: instanceID, OwnerEpoch: epoch,
				LeaseUntil: &until, LastSeq: 0, SnapshotVersion: 0, UpdatedAt: now,
			}).Error
		}
		if err != nil {
			return err
		}
		// 同实例续租：保持 epoch 不变，避免自己把自己 fencing。
		if room.OwnerInstance == instanceID {
			epoch = room.OwnerEpoch
			return tx.Model(&model.CollabRoom{}).Where("project_id = ?", projectID).Updates(map[string]any{
				"lease_until": until,
				"updated_at":  now,
			}).Error
		}
		// 其他实例持有且租约未过期：禁止夺主。
		if room.OwnerInstance != "" && room.LeaseUntil != nil && room.LeaseUntil.After(now) {
			return ErrRoomBusy
		}
		epoch = room.OwnerEpoch + 1
		return tx.Model(&model.CollabRoom{}).Where("project_id = ?", projectID).Updates(map[string]any{
			"owner_instance": instanceID,
			"owner_epoch":    epoch,
			"lease_until":    until,
			"updated_at":     now,
		}).Error
	})
	return epoch, err
}

func (s *PGRoomStore) AppendUpdate(projectID, instanceID string, epoch int64, authorID uint64, update []byte, lease time.Duration) (int64, error) {
	gdb := s.conn()
	if gdb == nil {
		return 0, ErrStoreUnavail
	}
	now := time.Now()
	var seq int64
	err := gdb.Transaction(func(tx *gorm.DB) error {
		var room model.CollabRoom
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("project_id = ?", projectID).First(&room).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrRoomNotFound
			}
			return err
		}
		if room.OwnerInstance != instanceID || room.OwnerEpoch != epoch {
			return ErrFenced
		}
		seq = room.LastSeq + 1
		if err := tx.Create(&model.DocUpdate{
			ProjectID: projectID, Seq: seq, Update: update,
			AuthorID: authorID, CreatedAt: now,
		}).Error; err != nil {
			return err
		}
		res := tx.Model(&model.CollabRoom{}).
			Where("project_id = ? AND owner_instance = ? AND owner_epoch = ?", projectID, instanceID, epoch).
			Updates(map[string]any{
				"last_seq":    seq,
				"lease_until": now.Add(lease),
				"updated_at":  now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrFenced
		}
		return touchProjectContentUpdatedAtTx(tx, projectID, now)
	})
	return seq, err
}

// SeedInitialDoc 为新建项目写入初始 userDoc 快照（作品包导入使用）。
// 仅当项目尚无任何文档快照时生效（幂等）；collab_rooms 预置 snapshot_version=1，
// 后续 Room Claim 取得写租约后按同一版本序列追加增量/快照。
func (s *PGRoomStore) SeedInitialDoc(projectID string, state []byte) error {
	if projectID == "" || len(state) == 0 {
		return nil
	}
	gdb := s.conn()
	if gdb == nil {
		return ErrStoreUnavail
	}
	now := time.Now()
	return gdb.Transaction(func(tx *gorm.DB) error {
		var snaps int64
		if err := tx.Model(&model.DocSnapshot{}).Where("project_id = ?", projectID).Count(&snaps).Error; err != nil {
			return err
		}
		if snaps > 0 {
			return nil
		}
		var room model.CollabRoom
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("project_id = ?", projectID).First(&room).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			if err := tx.Create(&model.CollabRoom{ProjectID: projectID, SnapshotVersion: 1, UpdatedAt: now}).Error; err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if err := tx.Model(&model.CollabRoom{}).Where("project_id = ?", projectID).
				Updates(map[string]any{"snapshot_version": 1, "updated_at": now}).Error; err != nil {
				return err
			}
		}
		return tx.Create(&model.DocSnapshot{
			ProjectID: projectID, Version: 1, State: state, LastSeq: 0, CreatedAt: now,
		}).Error
	})
}

// AppendDocUpdate 直接向项目文档追加一条增量（不经房间写租约），用于服务端修复历史导入项目的缺失画布。
// collab_rooms 尚无记录时创建；last_seq 在行锁下递增，与房间增量序列保持一致。
func (s *PGRoomStore) AppendDocUpdate(projectID string, authorID uint64, update []byte) (int64, error) {
	gdb := s.conn()
	if gdb == nil {
		return 0, ErrStoreUnavail
	}
	now := time.Now()
	var seq int64
	err := gdb.Transaction(func(tx *gorm.DB) error {
		var room model.CollabRoom
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("project_id = ?", projectID).First(&room).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			seq = 1
			if err := tx.Create(&model.CollabRoom{ProjectID: projectID, LastSeq: seq, UpdatedAt: now}).Error; err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			seq = room.LastSeq + 1
			if err := tx.Model(&model.CollabRoom{}).Where("project_id = ?", projectID).
				Updates(map[string]any{"last_seq": seq, "updated_at": now}).Error; err != nil {
				return err
			}
		}
		if err := tx.Create(&model.DocUpdate{
			ProjectID: projectID, Seq: seq, Update: update, AuthorID: authorID, CreatedAt: now,
		}).Error; err != nil {
			return err
		}
		return touchProjectContentUpdatedAtTx(tx, projectID, now)
	})
	return seq, err
}

func (s *PGRoomStore) SaveSnapshot(projectID, instanceID string, epoch int64, state []byte, lastSeq int64, keepWindow int64) (int64, error) {
	gdb := s.conn()
	if gdb == nil {
		return 0, ErrStoreUnavail
	}
	now := time.Now()
	var version int64
	err := gdb.Transaction(func(tx *gorm.DB) error {
		var room model.CollabRoom
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("project_id = ?", projectID).First(&room).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrRoomNotFound
			}
			return err
		}
		if room.OwnerInstance != instanceID || room.OwnerEpoch != epoch {
			return ErrFenced
		}
		version = room.SnapshotVersion + 1
		if err := tx.Create(&model.DocSnapshot{
			ProjectID: projectID, Version: version, State: state,
			LastSeq: lastSeq, CreatedAt: now,
		}).Error; err != nil {
			return err
		}
		// 只保留最新一份快照：旧版本仅占空间，读取始终取 version DESC 第一条。
		if err := tx.Where("project_id = ? AND version < ?", projectID, version).
			Delete(&model.DocSnapshot{}).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.CollabRoom{}).
			Where("project_id = ? AND owner_epoch = ?", projectID, epoch).
			Updates(map[string]any{"snapshot_version": version, "updated_at": now}).Error; err != nil {
			return err
		}
		if keepWindow < 0 {
			keepWindow = 0
		}
		if cutoff := lastSeq - keepWindow; cutoff > 0 {
			if err := tx.Where("project_id = ? AND seq <= ?", projectID, cutoff).
				Delete(&model.DocUpdate{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	return version, err
}
