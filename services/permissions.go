// Package services — permissions.go: dynamic action authorization with a
// compatibility fallback for roles created before the permission matrix.
package services

import (
	"context"
	"strings"
)

// LegacyPermission mirrors the pre-matrix Administration route policy. It is
// used only for a legacy role that has no permission rows at all.
func LegacyPermission(role Role, key string) bool {
	if role == RoleSuperAdmin {
		return true
	}
	parts := strings.SplitN(key, ".", 2)
	if len(parts) != 2 {
		return false
	}
	module, action := parts[0], parts[1]
	if module == "audit_logs" {
		return action == "view" && (role == RoleHRAdmin || role == RoleMD || role == RoleManager)
	}
	if module == "sales_dashboard" {
		return action == "view" || action == "export"
	}
	if module == "service_orders" {
		if action == "approve" {
			return role == RoleHRAdmin || role == RoleMD || role == RoleManager
		}
		if action == "delete" {
			return role == RoleHRAdmin || role == RoleMD || role == RoleManager || role == RoleLead
		}
		return action == "view" || action == "create" || action == "edit" || action == "export"
	}
	if module == "installation_plans" {
		if action == "view" {
			return true
		}
		return role == RoleHRAdmin || role == RoleMD || role == RoleManager || role == RoleLead
	}
	switch module {
	case "quotations":
		if action == "edit" || action == "delete" || action == "approve" {
			return role == RoleHRAdmin || role == RoleMD || role == RoleManager
		}
		return action == "view" || action == "create" || action == "export"
	case "customers", "products":
		if action == "view" || action == "export" {
			return true
		}
		return role == RoleHRAdmin || role == RoleMD || role == RoleManager || role == RoleLead
	case "leads":
		if action == "delete" || action == "approve" {
			return role == RoleHRAdmin || role == RoleMD || role == RoleManager || role == RoleLead
		}
		return action == "view" || action == "create" || action == "edit" || action == "export"
	case "opportunities", "orders":
		if action == "delete" {
			return role == RoleHRAdmin || role == RoleMD || role == RoleManager
		}
		if action == "approve" {
			return role == RoleHRAdmin || role == RoleMD || role == RoleManager || role == RoleLead
		}
		return action == "view" || action == "create" || action == "edit" || action == "export"
	}
	if action == "view" {
		return true
	}
	if role == RoleMD {
		return module == "settings" && action == "edit"
	}
	if role != RoleHRAdmin {
		return false
	}
	switch module {
	case "users":
		return action == "create" || action == "edit"
	case "roles", "stages", "custom_fields", "workflows", "automations", "hierarchy", "expense_rates":
		return action == "create" || action == "edit" || action == "delete"
	case "settings", "workspace", "labels":
		return action == "edit"
	default:
		return false
	}
}

// HasPermission resolves the caller's current, active role in their workspace.
// JWT contents remain compatible and are never trusted for dynamic grants.
func (p *Pool) HasPermission(ctx context.Context, principal Principal, key string) (bool, error) {
	var currentRole Role
	var granted, configured bool
	err := p.QueryRow(ctx, `
		SELECT u.role,
			EXISTS(SELECT 1 FROM role_permissions rp
				WHERE rp.role_id=u.role_id AND rp.workspace_id=u.workspace_id AND rp.permission_key=$2),
			EXISTS(SELECT 1 FROM role_permissions rp
				WHERE rp.role_id=u.role_id AND rp.workspace_id=u.workspace_id)
		FROM users u
		WHERE u.id=$1 AND u.workspace_id=client_workspace_id($3) AND u.is_active`,
		principal.UserID, key, principal.OrgID).Scan(&currentRole, &granted, &configured)
	if err != nil {
		return false, err
	}
	if currentRole == RoleSuperAdmin {
		return true, nil
	}
	if configured {
		return granted, nil
	}
	return LegacyPermission(currentRole, key), nil
}
