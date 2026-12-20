package service

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"

	dm "lingdong-api/apps/default/model"
)

// WorkListQuery 是公开/管理列表的筛选与分页。
type WorkListQuery struct {
	Category string
	Q        string
	Page     int
	PageSize int
	// Status 是 wire 字符串；管理端用，公开列表忽略。
	Status string
}

// AdminWorkPage 是管理端列表分页响应。
type AdminWorkPage struct {
	Page     int             `json:"page"`
	PageSize int             `json:"page_size"`
	Total    int64           `json:"total"`
	List     []AdminWorkView `json:"list"`
}

func applyQuery(q *gorm.DB, qq WorkListQuery) *gorm.DB {
	if v := strings.TrimSpace(qq.Category); v != "" {
		q = q.Where("category_id = ?", v)
	}
	if v := strings.TrimSpace(qq.Q); v != "" {
		if len([]rune(v)) > worksQueryMax {
			v = string([]rune(v)[:worksQueryMax])
		}
		q = q.Where(`title ILIKE ? ESCAPE '\'`, "%"+escapeLikePattern(v)+"%")
	}
	return q
}

// coverPaths 批量取封面路径，避免列表 N+1。
//
// pathOf 由调用方给定：公开面用 coverPathOf(slug, id)，管理端用 adminCoverPathOf(appID, id)。
// 只有存在封面资产的作品才会出现在返回值里（调用方据此回空串）。
func coverPaths(ctx context.Context, gdb *gorm.DB, works []dm.Work, pathOf func(workID string) string) map[string]string {
	out := make(map[string]string, len(works))
	if len(works) == 0 {
		return out
	}
	ids := make([]string, 0, len(works))
	for _, w := range works {
		ids = append(ids, w.ID)
	}
	var assets []dm.WorkAsset
	if err := gdb.WithContext(ctx).Where("work_id IN ? AND kind = ?", ids, dm.WorkAssetCover).
		Find(&assets).Error; err != nil {
		return out
	}
	for _, a := range assets {
		out[a.WorkID] = pathOf(a.WorkID)
	}
	return out
}

func summariesOf(ctx context.Context, gdb *gorm.DB, slug string, works []dm.Work, base ...string) []WorkSummaryView {
	userIDs := make([]uint64, 0, len(works))
	for _, w := range works {
		userIDs = append(userIDs, w.UserID)
	}
	names := authorNames(ctx, gdb, userIDs)
	covers := coverPaths(ctx, gdb, works, func(workID string) string { return coverPathOf(slug, workID, base...) })
	out := make([]WorkSummaryView, 0, len(works))
	for _, w := range works {
		out = append(out, WorkSummaryView{
			ID: w.ID, Title: w.Title, CategoryID: w.CategoryID,
			CategoryName: categoryName(w.CategoryID),
			CoverPath:    covers[w.ID],
			AuthorName:   authorDisplay(names[w.UserID]),
			CloneCount:   w.CloneCount, PublishedAt: w.PublishedAt,
		})
	}
	return out
}

// ListPublic 只返回已通过审核的作品。
func ListPublic(ctx context.Context, gdb *gorm.DB, appID uint64, slug string, qq WorkListQuery, bases ...string) (*WorkListPage, error) {
	page, size := normalizePage(qq.Page, qq.PageSize)
	base := applyQuery(gdb.WithContext(ctx).Model(&dm.Work{}).
		Where("app_id = ? AND status = ?", appID, dm.WorkStatusApproved), qq)
	var total int64
	if err := base.Count(&total).Error; err != nil {
		return nil, err
	}
	var works []dm.Work
	if err := base.Order("published_at DESC NULLS LAST, id DESC").
		Offset((page - 1) * size).Limit(size).Find(&works).Error; err != nil {
		return nil, err
	}
	return &WorkListPage{Page: page, PageSize: size, Total: total, List: summariesOf(ctx, gdb, slug, works, bases...)}, nil
}

// DetailPublic 只允许已通过审核的作品；其余按不存在处理。
func DetailPublic(ctx context.Context, gdb *gorm.DB, appID uint64, slug, workID string, base ...string) (*WorkDetailView, error) {
	var w dm.Work
	if err := gdb.WithContext(ctx).
		Where("id = ? AND app_id = ? AND status = ?", workID, appID, dm.WorkStatusApproved).
		First(&w).Error; err != nil {
		if isNotFound(err) {
			return nil, ErrWorkNotFound
		}
		return nil, err
	}
	return detailOf(ctx, gdb, slug, &w, base...)
}

func detailOf(ctx context.Context, gdb *gorm.DB, slug string, w *dm.Work, base ...string) (*WorkDetailView, error) {
	names := authorNames(ctx, gdb, []uint64{w.UserID})
	var project dm.WorkAsset
	err := gdb.WithContext(ctx).Where("work_id = ? AND kind = ?", w.ID, dm.WorkAssetProject).
		First(&project).Error
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	return &WorkDetailView{
		WorkSummaryView: WorkSummaryView{
			ID: w.ID, Title: w.Title, CategoryID: w.CategoryID,
			CategoryName: categoryName(w.CategoryID), CoverPath: coverPathOf(slug, w.ID, base...),
			AuthorName: authorDisplay(names[w.UserID]), CloneCount: w.CloneCount, PublishedAt: w.PublishedAt,
		},
		Description:      w.Description,
		VideoPath:        videoPathOf(slug, w.ID, base...),
		ProjectName:      w.ProjectName,
		ProjectSizeBytes: project.SizeBytes,
		SchemaVersion:    w.SchemaVersion,
	}, nil
}

// ListMine 返回当前用户全部（含草稿/驳回/下架）的作品。
func ListMine(ctx context.Context, gdb *gorm.DB, appID, userID uint64, slug string, base ...string) ([]MyWorkView, error) {
	var works []dm.Work
	if err := gdb.WithContext(ctx).
		Where("app_id = ? AND user_id = ?", appID, userID).
		Order("created_at DESC, id DESC").Limit(100).Find(&works).Error; err != nil {
		return nil, err
	}
	covers := coverPaths(ctx, gdb, works, func(workID string) string { return coverPathOf(slug, workID, base...) })
	out := make([]MyWorkView, 0, len(works))
	for _, w := range works {
		out = append(out, MyWorkView{
			ID: w.ID, Title: w.Title, Status: StatusWire(w.Status),
			RejectReason: w.RejectReason, CoverPath: covers[w.ID],
			CreatedAt: w.CreatedAt, PublishedAt: w.PublishedAt, CloneCount: w.CloneCount,
		})
	}
	return out, nil
}

// AdminList 返回应用下全部作品（可按状态与关键词过滤）。
func AdminList(ctx context.Context, gdb *gorm.DB, appID uint64, qq WorkListQuery, bases ...string) (*AdminWorkPage, error) {
	page, size := normalizePage(qq.Page, qq.PageSize)
	base := applyQuery(gdb.WithContext(ctx).Model(&dm.Work{}).Where("app_id = ?", appID), qq)
	if qq.Status != "" {
		if status, ok := WireStatus(qq.Status); ok {
			base = base.Where("status = ?", status)
		}
	}
	var total int64
	if err := base.Count(&total).Error; err != nil {
		return nil, err
	}
	var works []dm.Work
	if err := base.Order("created_at DESC, id DESC").
		Offset((page - 1) * size).Limit(size).Find(&works).Error; err != nil {
		return nil, err
	}
	userIDs := make([]uint64, 0, len(works))
	for _, w := range works {
		userIDs = append(userIDs, w.UserID)
	}
	names := authorNames(ctx, gdb, userIDs)
	covers := coverPaths(ctx, gdb, works, func(workID string) string { return adminCoverPathOf(appID, workID, bases...) })
	projectSizes := projectSizesOf(ctx, gdb, works)
	list := make([]AdminWorkView, 0, len(works))
	for _, w := range works {
		list = append(list, AdminWorkView{
			ID: w.ID, Title: w.Title, CategoryID: w.CategoryID,
			CategoryName: categoryName(w.CategoryID),
			AuthorName:   authorDisplay(names[w.UserID]),
			Status:       StatusWire(w.Status), RejectReason: w.RejectReason,
			CoverPath: covers[w.ID], VideoPath: adminVideoPathOf(appID, w.ID, bases...),
			Description: w.Description, ProjectName: w.ProjectName,
			ProjectSizeBytes: projectSizes[w.ID], SchemaVersion: w.SchemaVersion,
			CloneCount: w.CloneCount, CreatedAt: w.CreatedAt,
			SubmittedAt: w.SubmittedAt, PublishedAt: w.PublishedAt,
		})
	}
	return &AdminWorkPage{Page: page, PageSize: size, Total: total, List: list}, nil
}

// AdminDetail 返回任意状态的作品详情。
func AdminDetail(ctx context.Context, gdb *gorm.DB, appID uint64, workID string, base ...string) (*AdminWorkView, error) {
	var w dm.Work
	if err := gdb.WithContext(ctx).Where("id = ? AND app_id = ?", workID, appID).First(&w).Error; err != nil {
		if isNotFound(err) {
			return nil, ErrWorkNotFound
		}
		return nil, err
	}
	names := authorNames(ctx, gdb, []uint64{w.UserID})
	var project dm.WorkAsset
	_ = gdb.WithContext(ctx).Where("work_id = ? AND kind = ?", w.ID, dm.WorkAssetProject).First(&project).Error
	return &AdminWorkView{
		ID: w.ID, Title: w.Title, CategoryID: w.CategoryID,
		CategoryName: categoryName(w.CategoryID), AuthorName: authorDisplay(names[w.UserID]),
		Status: StatusWire(w.Status), RejectReason: w.RejectReason,
		CoverPath: adminCoverPathOf(appID, w.ID, base...), VideoPath: adminVideoPathOf(appID, w.ID, base...),
		Description: w.Description, ProjectName: w.ProjectName,
		ProjectSizeBytes: project.SizeBytes, SchemaVersion: w.SchemaVersion,
		CloneCount: w.CloneCount, CreatedAt: w.CreatedAt,
		SubmittedAt: w.SubmittedAt, PublishedAt: w.PublishedAt,
	}, nil
}

func projectSizesOf(ctx context.Context, gdb *gorm.DB, works []dm.Work) map[string]int64 {
	out := make(map[string]int64, len(works))
	if len(works) == 0 {
		return out
	}
	ids := make([]string, 0, len(works))
	for _, w := range works {
		ids = append(ids, w.ID)
	}
	var assets []dm.WorkAsset
	if err := gdb.WithContext(ctx).Where("work_id IN ? AND kind = ?", ids, dm.WorkAssetProject).
		Find(&assets).Error; err != nil {
		return out
	}
	for _, a := range assets {
		out[a.WorkID] = a.SizeBytes
	}
	return out
}

func isNotFound(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound)
}
