package canvasapi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/siteurl"
)

// projectAccess 解析当前用户对项目的访问能力；失败时直接写响应。
func projectAccess(c *gin.Context, projectID, capability string) (*acl.Access, bool) {
	acc, err := acl.RequireCapability(db.DB, c.GetUint64("user_id"), projectID, capability)
	if err != nil {
		failErr(c, err)
		return nil, false
	}
	return acc, true
}

// projectRole 解析并校验允许的角色集合；失败时直接写响应。
func projectRole(c *gin.Context, projectID string, allowed ...string) (*acl.Access, bool) {
	acc, err := acl.RequireRole(db.DB, c.GetUint64("user_id"), projectID, allowed...)
	if err != nil {
		failErr(c, err)
		return nil, false
	}
	return acc, true
}

// memberViewFromUser 组装成员视图。
func memberViewFromUser(m *model.ProjectMember, u *model.User) protocol.ProjectMemberView {
	v := protocol.ProjectMemberView{
		UserID:   m.UserID,
		Role:     m.Role,
		JoinedAt: m.JoinedAt.UTC().Format(time.RFC3339),
		IsOwner:  m.Role == model.ProjectRoleOwner,
	}
	if m.InvitedBy != nil {
		by := *m.InvitedBy
		v.InvitedBy = &by
	}
	if u != nil {
		v.Username = u.Username
		v.Avatar = u.Avatar
		v.Status = u.Status
	}
	return v
}

// loadMemberViews 查询项目全部成员（含用户公开信息），按角色优先级排序。
func loadMemberViews(gdb *gorm.DB, projectID string) ([]protocol.ProjectMemberView, error) {
	type row struct {
		UserID    uint64
		Role      string
		JoinedAt  time.Time
		InvitedBy *uint64
		Username  string
		Avatar    string
		Status    int16
	}
	var rows []row
	err := gdb.Table("project_members AS pm").
		Select("pm.user_id, pm.role, pm.joined_at, pm.invited_by, COALESCE(u.username, '') AS username, COALESCE(u.avatar, '') AS avatar, COALESCE(u.status, 1) AS status").
		Joins("LEFT JOIN users u ON u.id = pm.user_id").
		Where("pm.project_id = ?", projectID).
		Order("CASE pm.role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 WHEN 'editor' THEN 2 ELSE 3 END, pm.joined_at ASC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]protocol.ProjectMemberView, 0, len(rows))
	for i := range rows {
		r := rows[i]
		v := protocol.ProjectMemberView{
			UserID:   r.UserID,
			Username: r.Username,
			Avatar:   r.Avatar,
			Role:     r.Role,
			JoinedAt: r.JoinedAt.UTC().Format(time.RFC3339),
			Status:   r.Status,
			IsOwner:  r.Role == model.ProjectRoleOwner,
		}
		if r.InvitedBy != nil {
			by := *r.InvitedBy
			v.InvitedBy = &by
		}
		out = append(out, v)
	}
	return out, nil
}

// loadMemberView 查询单个成员视图。
func loadMemberView(gdb *gorm.DB, projectID string, userID uint64) (*protocol.ProjectMemberView, error) {
	var member model.ProjectMember
	if err := gdb.Where("project_id = ? AND user_id = ?", projectID, userID).First(&member).Error; err != nil {
		return nil, err
	}
	var user model.User
	_ = gdb.Select("id", "username", "avatar", "status").Where("id = ?", userID).First(&user).Error
	v := memberViewFromUser(&member, &user)
	return &v, nil
}

// loadUserPublicCard 返回用于邀请预览的最小公开信息（不含完整联系方式）。
func loadUserPublicCard(gdb *gorm.DB, userID uint64) (protocol.PublicUserCard, error) {
	var u model.User
	if err := gdb.Select("id", "username", "avatar", "email", "phone").Where("id = ?", userID).First(&u).Error; err != nil {
		return protocol.PublicUserCard{}, err
	}
	return protocol.PublicUserCard{
		UserID:   u.ID,
		Username: u.Username,
		Avatar:   u.Avatar,
	}, nil
}

// normalizeEmail / normalizePhone 与 verify.Normalize 的口径保持一致。
func normalizeEmail(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func normalizePhone(raw string) string {
	s := strings.TrimSpace(raw)
	replacer := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "")
	s = replacer.Replace(s)
	return strings.TrimLeft(s, "+")
}

func maskEmail(email string) string {
	email = strings.TrimSpace(email)
	at := strings.IndexByte(email, '@')
	if at <= 0 {
		return "***"
	}
	return email[:1] + "***" + email[at:]
}

func maskPhone(phone string) string {
	p := normalizePhone(phone)
	if len(p) <= 4 {
		return "***"
	}
	if len(p) <= 7 {
		return p[:2] + "***" + p[len(p)-2:]
	}
	return p[:3] + "****" + p[len(p)-4:]
}

// findUserByIdentifier 精确匹配唯一用户（禁止模糊/前缀/批量搜索）。
// 未找到统一返回 CanvasUserNotFound，避免泄露账号是否存在。
func findUserByIdentifier(gdb *gorm.DB, identifierType, identifier string) (*model.User, error) {
	ident := strings.TrimSpace(identifier)
	if ident == "" {
		return nil, errs.CanvasUserNotFound
	}
	var u model.User
	switch identifierType {
	case "userId":
		var id uint64
		if !parseUint64(ident, &id) || id == 0 {
			return nil, errs.CanvasUserNotFound
		}
		if err := gdb.Where("id = ?", id).First(&u).Error; err != nil {
			return nil, mapUserLookupErr(err)
		}
	case "username":
		if err := gdb.Where("username = ?", ident).First(&u).Error; err != nil {
			return nil, mapUserLookupErr(err)
		}
	case "email":
		email := normalizeEmail(ident)
		if email == "" {
			return nil, errs.CanvasUserNotFound
		}
		if err := gdb.Where("email <> '' AND lower(email) = ?", email).First(&u).Error; err != nil {
			return nil, mapUserLookupErr(err)
		}
	case "phone":
		phone := normalizePhone(ident)
		if phone == "" {
			return nil, errs.CanvasUserNotFound
		}
		if err := gdb.Where("phone <> '' AND ltrim(phone, '+') = ?", phone).First(&u).Error; err != nil {
			return nil, mapUserLookupErr(err)
		}
	default:
		return nil, errs.InvalidParam.WithMessage("不支持的标识类型")
	}
	return &u, nil
}

func mapUserLookupErr(err error) error {
	if err == gorm.ErrRecordNotFound {
		return errs.CanvasUserNotFound
	}
	return err
}

func parseUint64(s string, out *uint64) bool {
	if s == "" {
		return false
	}
	var v uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return false
		}
		v = v*10 + uint64(c-'0')
	}
	*out = v
	return true
}

// generateInviteToken 生成邀请链接令牌：CSPRNG ≥256bit，base64url 无填充。
func generateInviteToken() (token string, hash []byte, prefix string, err error) {
	buf := make([]byte, 32)
	if _, err = rand.Read(buf); err != nil {
		return "", nil, "", err
	}
	token = base64.RawURLEncoding.EncodeToString(buf)
	h := sha256.Sum256([]byte(token))
	prefix = token
	if len(prefix) > 8 {
		prefix = prefix[:8]
	}
	return token, h[:], prefix, nil
}

func hashInviteToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// inviteURL 构造 Web 邀请链接（hash 路由 fragment，不进 HTTP 访问日志）。
//
// Web 端以自身页面地址构造链接为主；这里只服务非浏览器调用方（桌面/CLI）与兼容返回：
// 受信 Web 来源 → 同源 /canvas/ 页面 → LD_ALLOWED_ORIGINS 第一条 → 请求入口基址。
// 不再回落 site_url（它只服务门户/管理台），避免生成打开到门户根的链接。
func inviteURL(c *gin.Context, token string) string {
	base := ""
	if webBase, ok := siteurl.BrowserBaseForWeb(c); ok {
		base = strings.TrimRight(webBase, "/")
	}
	if base == "" {
		base = strings.TrimRight(siteurl.TrustedWebBase(), "/")
	}
	if base == "" {
		base = strings.TrimRight(siteurl.Base(c), "/")
	}
	if base == "" {
		base = strings.TrimRight(siteurl.FromRequest(c), "/")
	}
	return base + "/#/invite/" + token
}

func parseUintParam(raw string) (uint64, bool) {
	var v uint64
	if !parseUint64(strings.TrimSpace(raw), &v) || v == 0 {
		return 0, false
	}
	return v, true
}

func projectNameOf(projectID string) string {
	var p model.CanvasProject
	if err := db.DB.Select("name").Where("id = ?", projectID).First(&p).Error; err != nil {
		return ""
	}
	return p.Name
}

// projectRoleLabel 返回角色中文名（系统消息/展示统一口径）。
func projectRoleLabel(role string) string {
	switch role {
	case model.ProjectRoleOwner:
		return "所有者"
	case model.ProjectRoleAdmin:
		return "管理员"
	case model.ProjectRoleEditor:
		return "编辑者"
	case model.ProjectRoleViewer:
		return "查看者"
	default:
		return role
	}
}

func userSummary(userID uint64) (username, avatar string) {
	return userSummaryTx(db.DB, userID)
}

// userSummaryTx 与 userSummary 等价，但复用调用方事务连接：
// 事务内再走全局连接池会在高并发下「事务占满连接池 → 事务内再申请连接」死锁。
func userSummaryTx(gdb *gorm.DB, userID uint64) (username, avatar string) {
	if userID == 0 {
		return "", ""
	}
	var u model.User
	if err := gdb.Select("username", "avatar").Where("id = ?", userID).First(&u).Error; err != nil {
		return "", ""
	}
	return u.Username, u.Avatar
}
