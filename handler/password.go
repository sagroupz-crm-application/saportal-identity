package handler

import (
	"net/http"

	"golang.org/x/crypto/bcrypt"

	"identity/services"
)

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// ChangePassword lets the authenticated user replace a temporary or existing
// password. The request and audit event never contain either credential.
func (h *Handler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req changePasswordRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.CurrentPassword == "" || req.NewPassword == "" {
		services.Error(w, r, services.BadRequest("current and new passwords are required"))
		return
	}
	if req.CurrentPassword == req.NewPassword {
		services.Error(w, r, services.BadRequest("new password must be different from the current password"))
		return
	}
	if err := h.PasswordPolicy.Validate(req.NewPassword); err != nil {
		services.Error(w, r, services.BadRequest(err.Error()))
		return
	}
	var stored string
	if err := h.DB.QueryRow(r.Context(), `SELECT password_hash FROM users WHERE id=$1 AND is_active`, p.UserID).Scan(&stored); err != nil {
		services.Error(w, r, services.Unauthorized("account unavailable"))
		return
	}
	if !passwordMatches(stored, req.CurrentPassword) {
		services.Error(w, r, services.Unauthorized("current password is incorrect"))
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(normalizePassword(req.NewPassword)), bcrypt.DefaultCost)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.DB.Exec(r.Context(), `UPDATE users SET password_hash=$2,must_change_password=false,
		failed_login_attempts=0,locked_until=NULL,updated_at=now() WHERE id=$1`, p.UserID, string(hash)); err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "user", p.UserID, "password_changed", "", `{"must_change_password":false}`)
	services.JSON(w, http.StatusOK, map[string]bool{"must_change_password": false})
}
