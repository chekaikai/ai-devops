package identity

import "testing"

func TestRoleValid(t *testing.T) {
	valid := []Role{RoleViewer, RoleApprover, RoleOperator, RoleAdmin}
	for _, r := range valid {
		if !r.Valid() {
			t.Errorf("%q 应为合法角色", r)
		}
	}
	invalid := []Role{"root", "superuser", ""}
	for _, r := range invalid {
		if r.Valid() {
			t.Errorf("%q 应为非法角色", r)
		}
	}
}

func TestRolePermissions(t *testing.T) {
	cases := []struct {
		role       Role
		canWrite   bool
		canApprove bool
	}{
		{RoleViewer, false, false},
		{RoleApprover, false, true},
		{RoleOperator, true, false},
		{RoleAdmin, true, true},
	}
	for _, c := range cases {
		if got := c.role.CanWrite(); got != c.canWrite {
			t.Errorf("%q CanWrite = %v, want %v", c.role, got, c.canWrite)
		}
		if got := c.role.CanApprove(); got != c.canApprove {
			t.Errorf("%q CanApprove = %v, want %v", c.role, got, c.canApprove)
		}
	}
}

func TestRoleLabel(t *testing.T) {
	if RoleAdmin.Label() != "管理员" {
		t.Errorf("admin Label = %q", RoleAdmin.Label())
	}
	// 未知角色回退到原始字符串。
	if got := Role("nobody").Label(); got != "nobody" {
		t.Errorf("未知角色 Label = %q", got)
	}
}
