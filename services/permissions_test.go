package services

import "testing"

func TestLegacyPermissionCompatibility(t *testing.T) {
	tests := []struct {
		role Role
		key  string
		want bool
	}{
		{RoleSuperAdmin, "users.delete", true},
		{RoleHRAdmin, "users.create", true},
		{RoleHRAdmin, "roles.delete", true},
		{RoleHRAdmin, "settings.edit", true},
		{RoleHRAdmin, "internal_divisions.edit", false},
		{RoleMD, "settings.edit", true},
		{RoleMD, "settings.delete", false},
		{RoleManager, "audit_logs.view", true},
		{RoleManager, "audit_logs.export", false},
		{RoleEmployee, "stages.view", true},
		{RoleEmployee, "stages.edit", false},
		{RoleLead, "users.view", true},
		{RoleLead, "users.create", false},
		{RoleHRAdmin, "unknown.edit", false},
		{RoleHRAdmin, "malformed", false},
	}
	for _, test := range tests {
		if got := LegacyPermission(test.role, test.key); got != test.want {
			t.Errorf("LegacyPermission(%s,%s)=%v, want %v", test.role, test.key, got, test.want)
		}
	}
}
