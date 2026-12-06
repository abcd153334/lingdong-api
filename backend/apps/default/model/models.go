package model

// Models 返回默认应用模块的全部 GORM 模型。
func Models() []any {
	return []any{
		&SiteSettings{},
		&SiteGalleryItem{},
		&SiteTutorial{},
		&SiteNavLink{},
		&SiteImage{},
		&Media{},
	}
}
