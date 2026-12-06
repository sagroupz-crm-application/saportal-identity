package handler

import (
	"net/http"

	"github.com/google/uuid"

	"identity/services"
)

// ListWorkflowUsers is the deliberately limited directory used by delegation
// and runtime resolution controls. It exposes no credentials or personnel data.
func (h *Handler) ListWorkflowUsers(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `SELECT id,name,employee_code FROM users
		WHERE workspace_id=client_workspace_id($1) AND is_active ORDER BY name LIMIT 500`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id uuid.UUID
		var name string
		var employeeCode *string
		if err := rows.Scan(&id, &name, &employeeCode); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": id, "name": name, "employee_code": employeeCode})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}
