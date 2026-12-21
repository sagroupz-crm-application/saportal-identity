package handler

import (
	"net/http"

	"github.com/google/uuid"

	"identity/services"
)

// ListWorkflowUsers is the deliberately limited directory used by delegation,
// runtime resolution controls, and sales hierarchy filters. It exposes no
// credentials or private personnel data.
func (h *Handler) ListWorkflowUsers(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `
		SELECT u.id, u.name, u.employee_code, u.role::text,
		       COALESCE(NULLIF(ro.name, ''), initcap(replace(u.role::text, '_', ' '))),
		       u.manager_id,
		       resolve_user_data_scope(u.id, 'sales_dashboard')
		FROM users u
		LEFT JOIN roles ro ON ro.id = u.role_id
		WHERE u.workspace_id = client_workspace_id($1) AND u.is_active
		ORDER BY u.name LIMIT 500`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id uuid.UUID
		var name, role, roleName, salesScope string
		var employeeCode *string
		var managerID *uuid.UUID
		if err := rows.Scan(&id, &name, &employeeCode, &role, &roleName, &managerID, &salesScope); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{
			"id": id, "name": name, "employee_code": employeeCode,
			"role": role, "role_name": roleName, "manager_id": managerID,
			"sales_scope": salesScope,
		})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}
