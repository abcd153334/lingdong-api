package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

func TestBrandDocsDefaultsAndCustom(t *testing.T) {
	gdb := withAppDB(t)
	ctx := context.Background()
	a := seedAppRow(t, gdb, "docs-app")
	if err := gdb.Model(&model.App{}).Where("id = ?", a.ID).Update("display_name", "示例产品").Error; err != nil {
		t.Fatalf("写展示名失败: %v", err)
	}
	a, err := Get(ctx, gdb, a.ID)
	if err != nil {
		t.Fatalf("重读应用失败: %v", err)
	}

	docs, err := DocsOf(ctx, gdb, a.ID)
	if err != nil {
		t.Fatalf("读取默认文档失败: %v", err)
	}
	if len(docs.Docs) != 5 {
		t.Fatalf("默认文档数 = %d，期望 5", len(docs.Docs))
	}
	for _, d := range docs.Docs {
		if strings.TrimSpace(d.Content) == "" {
			t.Fatalf("文档 %s 默认正文为空", d.Key)
		}
		if strings.Contains(d.Content, "{{app_name}}") {
			t.Fatalf("文档 %s 未替换 app_name 占位符", d.Key)
		}
	}
	if !strings.Contains(docs.Docs[0].Content, "示例产品") {
		t.Fatalf("默认模板应包含展示名，实际 %q", docs.Docs[0].Content[:min(60, len(docs.Docs[0].Content))])
	}

	if _, err := SaveBrandDoc(ctx, gdb, a.ID, "terms", "## 自定义用户协议\n\n这是自定义正文"); err != nil {
		t.Fatalf("保存自定义正文失败: %v", err)
	}
	current, err := Get(ctx, gdb, a.ID)
	if err != nil {
		t.Fatalf("重读应用失败: %v", err)
	}
	view, err := AdminBrandDocOf(current, "terms")
	if err != nil {
		t.Fatalf("读取管理端文档失败: %v", err)
	}
	if view.IsDefault || view.Content != "## 自定义用户协议\n\n这是自定义正文" {
		t.Fatalf("自定义正文回显不对: %+v", view)
	}
	if !strings.Contains(view.DefaultContent, "示例产品") {
		t.Fatalf("默认模板应保留展示名: %q", view.DefaultContent)
	}
	summaries := BrandDocSummariesOf(current)
	if summaries[0].Key != "terms" || summaries[0].IsDefault {
		t.Fatalf("terms 摘要应为已自定义: %+v", summaries[0])
	}

	if _, err := ResetBrandDoc(ctx, gdb, a.ID, "terms"); err != nil {
		t.Fatalf("恢复默认失败: %v", err)
	}
	current, err = Get(ctx, gdb, a.ID)
	if err != nil {
		t.Fatalf("恢复后重读失败: %v", err)
	}
	view, err = AdminBrandDocOf(current, "terms")
	if err != nil {
		t.Fatalf("恢复后读取失败: %v", err)
	}
	if !view.IsDefault || view.Content != view.DefaultContent {
		t.Fatalf("恢复默认后应回到默认模板: %+v", view)
	}
}

func TestBrandDocValidation(t *testing.T) {
	gdb := withAppDB(t)
	ctx := context.Background()
	a := seedAppRow(t, gdb, "docs-invalid")

	cases := []struct {
		name    string
		key     string
		content string
		want    string
	}{
		{"未知 key", "nope", "正文", "文档标识不合法"},
		{"空内容", "terms", "   ", "文档正文不能为空"},
		{"超长", "terms", strings.Repeat("字", MaxBrandDocRunes+1), "文档正文不超过 20000 个字符"},
	}
	for _, c := range cases {
		if _, err := SaveBrandDoc(ctx, gdb, a.ID, c.key, c.content); err == nil {
			t.Fatalf("%s：期望报错", c.name)
		} else {
			var de *BrandDocInputError
			if !errors.As(err, &de) || de.Message != c.want {
				t.Fatalf("%s：错误 = %v，期望文案 %q", c.name, err, c.want)
			}
		}
	}
	if _, err := SaveBrandDoc(ctx, gdb, 99999999, "terms", "正文"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在应用应返回 ErrNotFound，实际 %v", err)
	}
}

func TestSaveBrandRejectsMissingWechatQR(t *testing.T) {
	gdb := withAppDB(t)
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() { db.DB = prev })
	if err := gdb.AutoMigrate(&model.Icon{}); err != nil {
		t.Fatalf("迁移 icons 失败: %v", err)
	}
	ctx := context.Background()
	a := seedAppRow(t, gdb, "brand-qr-app")
	in, msg := NormalizeBrand(BrandInput{
		DisplayName:  "二维码应用",
		WechatQRIcon: "upload:01j9z3k4m5n6p7q8r9s0t1v2w3",
	})
	if msg != "" {
		t.Fatalf("形状校验不应失败: %s", msg)
	}
	if err := SaveBrand(ctx, gdb, a.ID, in); !errors.Is(err, ErrIconInvalid) {
		t.Fatalf("不存在的 upload 二维码应返回 ErrIconInvalid，实际 %v", err)
	}
}


