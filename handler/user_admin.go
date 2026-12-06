package handler

import (
	"net/http"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"identity/services"
)

// CheckUserUnique provides a debounced, workspace-scoped availability check.
func (h *Handler) CheckUserUnique(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	field := r.URL.Query().Get("field")
	value := strings.TrimSpace(r.URL.Query().Get("value"))
	column := map[string]string{"email": "email::text", "username": "username::text", "employee_code": "employee_code"}[field]
	if column == "" || value == "" || len(value) > 320 {
		services.Error(w, r, services.BadRequest("a supported field and value are required"))
		return
	}
	exclude := r.URL.Query().Get("exclude_id")
	if exclude != "" {
		if _, err := uuid.Parse(exclude); err != nil {
			services.Error(w, r, services.BadRequest("exclude_id must be a valid user id"))
			return
		}
	}
	var exists bool
	if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM users
		WHERE workspace_id=client_workspace_id($1) AND lower(`+column+`)=lower($2)
		  AND ($3::text='' OR id<>$3::uuid))`, p.OrgID, value, exclude).Scan(&exists); err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"field": field, "available": !exists})
}

// ResetUserPassword returns a one-time generated secret and never audits it.
func (h *Handler) ResetUserPassword(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	uid, err := uuid.Parse(id)
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid user id"))
		return
	}
	temporary := randomPassword()
	hash, err := bcrypt.GenerateFromPassword([]byte(normalizePassword(temporary)), bcrypt.DefaultCost)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	tag, err := h.DB.Exec(r.Context(), `UPDATE users SET password_hash=$3,must_change_password=true,
		failed_login_attempts=0,locked_until=NULL,updated_at=now()
		WHERE id=$1 AND workspace_id=client_workspace_id($2) AND org_in_subtree(org_id,$2)`, id, p.OrgID, string(hash))
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("user not found"))
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "user", uid, "password_reset", "", `{"must_change_password":true}`)
	services.JSON(w, http.StatusOK, map[string]any{"temporary_password": temporary, "must_change_password": true})
}

// UnlockUser clears persisted lockout state without changing the password.
func (h *Handler) UnlockUser(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	uid, err := uuid.Parse(id)
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid user id"))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `UPDATE users SET failed_login_attempts=0,locked_until=NULL,updated_at=now()
		WHERE id=$1 AND workspace_id=client_workspace_id($2) AND org_in_subtree(org_id,$2)`, id, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("user not found"))
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "user", uid, "account_unlocked", "", `{"locked_until":null}`)
	services.JSON(w, http.StatusOK, map[string]string{"status": "unlocked"})
}
