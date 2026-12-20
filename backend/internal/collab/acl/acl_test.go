package acl

import "testing"

func TestRoleCapabilities(t *testing.T) {
	cases := []struct {
		role                string
		edit, team, setting bool
		chat, owner         bool
	}{
		{"owner", true, true, true, true, true},
		{"admin", true, true, true, true, false},
		{"editor", true, false, false, true, false},
		{"viewer", false, false, false, false, false},
	}
	for _, c := range cases {
		if CanEdit(c.role) != c.edit || CanManageMembers(c.role) != c.team ||
			CanManageSettings(c.role) != c.setting || CanSendChat(c.role) != c.chat || IsOwner(c.role) != c.owner {
			t.Fatalf("角色 %s 能力矩阵不符", c.role)
		}
		if !CanRead(c.role) {
			t.Fatalf("角色 %s 应可读", c.role)
		}
	}
	if ValidRole("superadmin") || ValidInviteRole("owner") || !ValidInviteRole("viewer") {
		t.Fatal("角色校验错误")
	}
}

func TestMemberGenerationGate(t *testing.T) {
	if !CanGenerate("owner", false) {
		t.Fatal("owner 始终可生成")
	}
	if CanGenerate("admin", false) || CanGenerate("editor", false) || CanGenerate("viewer", true) {
		t.Fatal("关闭开关或 viewer 不可生成")
	}
	if !CanGenerate("admin", true) || !CanGenerate("editor", true) {
		t.Fatal("开启开关后 admin/editor 可生成")
	}
}

func TestManageAndGrantRoleBoundaries(t *testing.T) {
	if CanManageMember("admin", "owner") || CanManageMember("admin", "admin") {
		t.Fatal("admin 不能管理 owner/同级 admin")
	}
	if !CanManageMember("admin", "editor") || !CanManageMember("owner", "admin") {
		t.Fatal("合法的下级管理应允许")
	}
	if CanManageMember("editor", "viewer") || CanManageMember("owner", "owner") {
		t.Fatal("editor 无管理权，owner 不能管理自身 owner 记录")
	}
	if CanGrantRole("admin", "owner") || !CanGrantRole("admin", "admin") || !CanGrantRole("owner", "admin") {
		t.Fatal("授予角色边界错误")
	}
	if CanGrantRole("editor", "viewer") {
		t.Fatal("editor 不可授予角色")
	}
}
