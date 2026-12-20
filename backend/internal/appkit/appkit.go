// Package appkit 是应用包（App Module）的唯一契约层。
//
// 边界（改之前先读）：
//   - 本包只允许依赖 gin，不依赖 db/model/service，避免“db 引入模块模型、模块服务引入 db”形成环；
//   - 应用模块的 model/schema 子包必须保持无业务依赖，分别只被 db 的生成文件引用；
//   - 模块页签只描述管理台元数据，具体 React 组件由 web/src/apps/<slug> 提供。
package appkit

import "github.com/gin-gonic/gin"

// Module 是一个应用包的静态契约。
//
// 路由注册由生成式注册表在启动期调用；没有运行期热插拔。
type Module interface {
	// Slug 是应用标识，必须与目录名、apps.slug 一致。
	Slug() string
	// Name 是管理台展示的应用包名称。
	Name() string
	// AdminTabs 是该模块贡献给应用管理弹窗的页签。
	AdminTabs() []AdminTab
	// RegisterPublic 在 /api/apps 公开组上注册模块自己的公开接口。
	RegisterPublic(rg *gin.RouterGroup)
	// RegisterUserRead 在「已鉴权 → ScopeGuard」的 /api/apps 分组上注册用户只读接口。
	// 调用方必须先挂 UserTokenAuth：ScopeGuard 依赖它写入的 user_id。
	RegisterUserRead(rg *gin.RouterGroup)
	// RegisterUserWrite 同上，但分组挂的是 SessionTokenAuth（仅会话票）。
	RegisterUserWrite(rg *gin.RouterGroup)
	// RegisterAdmin 在已挂管理员鉴权的 /api/admin 组上注册模块自己的管理接口。
	RegisterAdmin(rg *gin.RouterGroup)
}

// AdminTab 是模块贡献的管理台页签元数据。
type AdminTab struct {
	Key   string
	Label string
	// Order 只影响模块页签之间的顺序；核心页签恒在模块页签之前。
	Order int
}

// Index 是模块向 db 包声明的索引。
//
// 放在 appkit 而不是 db：db 会 import 模块的 schema 包，若 schema 反 import db 会形成环。
type Index struct {
	Name     string
	SQL      string
	Required bool
}
