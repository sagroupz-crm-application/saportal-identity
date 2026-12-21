// Package handler — roles.go: workspace-scoped dynamic role management.
package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"identity/services"
)

type RoleDTO struct {
	ID          uuid.UUID         `json:"id"`
	Name        string            `json:"name"`
	Description *string           `json:"description,omitempty"`
	BaseRole    services.Role     `json:"base_role"`
	Menus       []string          `json:"menus"`
	Permissions []string          `json:"permissions"`
	// DataScopes maps a feature key (attendance, visits, …) to the row-level
	// visibility its holders get: "self" | "team" | "all". Empty means the
	// base-role default.
	DataScopes  map[string]string `json:"data_scopes"`
	IsSystem    bool              `json:"is_system"`
	UserCount   int               `json:"user_count"`
}

func (h *Handler) ListRoles(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `
		SELECT r.id,r.name,r.description,r.base_role,r.menus,r.is_system,r.data_scopes,
		       (SELECT count(*) FROM users u WHERE u.role_id=r.id),
		       COALESCE((SELECT jsonb_agg(rp.permission_key ORDER BY rp.permission_key)
		                 FROM role_permissions rp
		                 WHERE rp.role_id=r.id AND rp.workspace_id=r.workspace_id),'[]'::jsonb)
		FROM roles r WHERE r.workspace_id=client_workspace_id($1)
		ORDER BY r.is_system DESC,r.name`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []RoleDTO{}
	for rows.Next() {
		var ro RoleDTO
		var menus, permissions, scopes json.RawMessage
		if err := rows.Scan(&ro.ID, &ro.Name, &ro.Description, &ro.BaseRole, &menus, &ro.IsSystem, &scopes, &ro.UserCount, &permissions); err != nil {
			services.Error(w, r, err)
			return
		}
		ro.Menus = []string{}
		ro.Permissions = []string{}
		ro.DataScopes = map[string]string{}
		_ = json.Unmarshal(menus, &ro.Menus)
		_ = json.Unmarshal(permissions, &ro.Permissions)
		_ = json.Unmarshal(scopes, &ro.DataScopes)
		out = append(out, ro)
	}
	if err := rows.Err(); err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

type roleRequest struct {
	Name        string            `json:"name"`
	Description *string           `json:"description"`
	BaseRole    services.Role     `json:"base_role"`
	Menus       []string          `json:"menus"`
	Permissions []string          `json:"permissions"`
	// DataScopes nil = leave untouched (update) or default (create).
	DataScopes  map[string]string `json:"data_scopes"`
}

var scopeFeatureKeys = map[string]bool{
	"sales_dashboard": true, "opportunities": true, "sales_targets": true, "service_orders": true,
	"attendance": true, "visits": true, "timesheets": true,
	"leaves": true, "expense_claims": true, "goals": true,
}

var validScopeValues = map[string]bool{
	"": true, "self": true, "direct_reports": true, "team": true, "subtree": true, "all": true,
}

func validateDataScopes(scopes map[string]string) error {
	for feature, scope := range scopes {
		if !scopeFeatureKeys[feature] {
			return services.BadRequest("unknown data scope feature: " + feature)
		}
		if !validScopeValues[scope] {
			return services.BadRequest("invalid scope " + scope + " for " + feature + " (use self, direct_reports, subtree, team or all)")
		}
	}
	return nil
}

func validatePermissionKeys(ctx context.Context, tx services.Querier, orgID uuid.UUID, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, key := range keys {
		if seen[key] {
			return services.BadRequest("duplicate permission: " + key)
		}
		seen[key] = true
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM permissions
		WHERE workspace_id=client_workspace_id($1) AND key=ANY($2)`, orgID, keys).Scan(&count); err != nil {
		return err
	}
	if count != len(keys) {
		return services.BadRequest("one or more permissions are not available in this workspace")
	}
	return nil
}

func replaceRolePermissions(ctx context.Context, tx services.Querier, orgID, roleID uuid.UUID, keys []string) error {
	if err := validatePermissionKeys(ctx, tx, orgID, keys); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM role_permissions WHERE role_id=$1 AND workspace_id=client_workspace_id($2)`, roleID, orgID); err != nil {
		return err
	}
	for _, key := range keys {
		if _, err := tx.Exec(ctx, `INSERT INTO role_permissions(role_id,permission_key,workspace_id)
			VALUES($1,$2,client_workspace_id($3))`, roleID, key, orgID); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) CreateRole(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req roleRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || !req.BaseRole.Valid() {
		services.Error(w, r, services.BadRequest("name and a valid base_role are required"))
		return
	}
	if err := validateDataScopes(req.DataScopes); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Menus == nil {
		req.Menus = []string{}
	}
	if req.DataScopes == nil {
		req.DataScopes = map[string]string{}
	}
	menus, _ := json.Marshal(req.Menus)
	scopes, _ := json.Marshal(req.DataScopes)
	newJSON, _ := json.Marshal(req)
	var id uuid.UUID
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if err := tx.QueryRow(r.Context(), `INSERT INTO roles(workspace_id,name,description,base_role,menus,data_scopes)
			VALUES(client_workspace_id($1),$2,$3,$4,$5::jsonb,COALESCE(NULLIF($6,'{}')::jsonb,'{}'::jsonb)) RETURNING id`, p.OrgID, req.Name, req.Description, req.BaseRole, string(menus), string(scopes)).Scan(&id); err != nil {
			return err
		}
		// nil preserves the database base-role template; an explicit array is the
		// administrator's complete matrix, including an intentionally empty one.
		if req.Permissions != nil {
			return replaceRolePermissions(r.Context(), tx, p.OrgID, id, req.Permissions)
		}
		return nil
	})
	if err != nil {
		if strings.Contains(err.Error(), "roles_workspace_name_key") {
			services.Error(w, r, services.Conflict("a role with this name already exists"))
			return
		}
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "role", id, "create", "", string(newJSON))
	services.JSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (h *Handler) UpdateRole(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var req roleRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.BaseRole != "" && !req.BaseRole.Valid() {
		services.Error(w, r, services.BadRequest("invalid base_role"))
		return
	}
	if err := validateDataScopes(req.DataScopes); err != nil {
		services.Error(w, r, err)
		return
	}
	var menus any
	if req.Menus != nil {
		b, _ := json.Marshal(req.Menus)
		menus = string(b)
	}
	var scopes any
	if req.DataScopes != nil {
		b, _ := json.Marshal(req.DataScopes)
		scopes = string(b)
	}
	roleID, parseErr := uuid.Parse(id)
	if parseErr != nil {
		services.Error(w, r, services.BadRequest("invalid role id"))
		return
	}
	var oldJSON, newJSON []byte
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		var old RoleDTO
		var oldMenus, oldScopes, oldPerms json.RawMessage
		if err := tx.QueryRow(r.Context(), `SELECT id,name,description,base_role,menus,is_system,data_scopes,
			COALESCE((SELECT jsonb_agg(rp.permission_key ORDER BY rp.permission_key)
			          FROM role_permissions rp WHERE rp.role_id=roles.id AND rp.workspace_id=roles.workspace_id),'[]'::jsonb)
			FROM roles WHERE id=$1 AND workspace_id=client_workspace_id($2) FOR UPDATE`, id, p.OrgID).
			Scan(&old.ID, &old.Name, &old.Description, &old.BaseRole, &oldMenus, &old.IsSystem, &oldScopes, &oldPerms); err != nil {
			return services.NotFound("role not found")
		}
		old.Menus, old.Permissions, old.DataScopes = []string{}, []string{}, map[string]string{}
		_ = json.Unmarshal(oldMenus, &old.Menus)
		_ = json.Unmarshal(oldScopes, &old.DataScopes)
		_ = json.Unmarshal(oldPerms, &old.Permissions)
		oldJSON, _ = json.Marshal(old)
		tag, err := tx.Exec(r.Context(), `UPDATE roles SET name=COALESCE(NULLIF($2,''),name),
			description=COALESCE($3,description),base_role=COALESCE(NULLIF($4::text,'')::user_role,base_role),
			menus=COALESCE($5::jsonb,menus),data_scopes=COALESCE($6::jsonb,data_scopes),updated_at=now()
			WHERE id=$1 AND workspace_id=client_workspace_id($7)`, id, req.Name, req.Description, req.BaseRole, menus, scopes, p.OrgID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return services.NotFound("role not found")
		}
		if req.Permissions != nil {
			if err := replaceRolePermissions(r.Context(), tx, p.OrgID, roleID, req.Permissions); err != nil {
				return err
			}
		}
		newJSON, _ = json.Marshal(req)
		return nil
	})
	if err != nil {
		if strings.Contains(err.Error(), "roles_workspace_name_key") {
			services.Error(w, r, services.Conflict("a role with this name already exists"))
			return
		}
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "role", roleID, "update", string(oldJSON), string(newJSON))
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (h *Handler) DeleteRole(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	roleID, parseErr := uuid.Parse(id)
	if parseErr != nil {
		services.Error(w, r, services.BadRequest("invalid role id"))
		return
	}
	var old RoleDTO
	var oldMenus, oldScopes, oldPerms json.RawMessage
	err := h.DB.QueryRow(r.Context(), `SELECT r.id,r.name,r.description,r.base_role,r.menus,r.is_system,r.data_scopes,
		(SELECT count(*) FROM users WHERE role_id=r.id),
		COALESCE((SELECT jsonb_agg(rp.permission_key ORDER BY rp.permission_key)
		          FROM role_permissions rp WHERE rp.role_id=r.id AND rp.workspace_id=r.workspace_id),'[]'::jsonb)
		FROM roles r WHERE r.id=$1 AND r.workspace_id=client_workspace_id($2)`, id, p.OrgID).
		Scan(&old.ID, &old.Name, &old.Description, &old.BaseRole, &oldMenus, &old.IsSystem, &oldScopes, &old.UserCount, &oldPerms)
	if err != nil {
		services.Error(w, r, services.NotFound("role not found"))
		return
	}
	if old.IsSystem {
		services.Error(w, r, services.BadRequest("system roles cannot be deleted"))
		return
	}
	if old.UserCount > 0 {
		services.Error(w, r, services.Conflict("role is still assigned to users — reassign them first"))
		return
	}
	old.Menus, old.Permissions, old.DataScopes = []string{}, []string{}, map[string]string{}
	_ = json.Unmarshal(oldMenus, &old.Menus)
	_ = json.Unmarshal(oldScopes, &old.DataScopes)
	_ = json.Unmarshal(oldPerms, &old.Permissions)
	if _, err = h.DB.Exec(r.Context(), `DELETE FROM roles WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID); err != nil {
		services.Error(w, r, err)
		return
	}
	oldJSON, _ := json.Marshal(old)
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "role", roleID, "delete", string(oldJSON), "")
	services.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
