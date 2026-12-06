// Package handler — permissions.go: permission registry and base-role templates.
package handler

import (
	"net/http"

	"identity/services"
)

type permissionDTO struct {
	Key    string `json:"key"`
	Module string `json:"module"`
	Action string `json:"action"`
}

// ListPermissions returns this workspace's registry plus templates used to
// pre-fill a newly created role. Grants themselves remain role-specific.
func (h *Handler) ListPermissions(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `
		SELECT key,module,action FROM permissions
		WHERE workspace_id=client_workspace_id($1) ORDER BY module,action`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	registry := []permissionDTO{}
	templates := map[string][]string{
		string(services.RoleSuperAdmin): {}, string(services.RoleHRAdmin): {},
		string(services.RoleMD): {}, string(services.RoleManager): {},
		string(services.RoleLead): {}, string(services.RoleMarketing): {},
		string(services.RoleEmployee): {},
	}
	for rows.Next() {
		var permission permissionDTO
		if err := rows.Scan(&permission.Key, &permission.Module, &permission.Action); err != nil {
			services.Error(w, r, err)
			return
		}
		registry = append(registry, permission)
		for base := range templates {
			if services.LegacyPermission(services.Role(base), permission.Key) {
				templates[base] = append(templates[base], permission.Key)
			}
		}
	}
	if err := rows.Err(); err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": registry, "templates": templates})
}
