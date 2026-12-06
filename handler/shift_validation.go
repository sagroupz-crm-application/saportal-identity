package handler

import (
	"net/http"
	"strings"

	"github.com/google/uuid"

	"identity/services"
)

// validateShiftAssignment verifies a user shift against the target
// organization's client-owned shift definitions. Empty means first/default.
func (h *Handler) validateShiftAssignment(r *http.Request, orgID uuid.UUID, key *string) error {
	if key == nil || strings.TrimSpace(*key) == "" {
		return nil
	}
	var valid bool
	err := h.DB.QueryRow(r.Context(), `
		SELECT EXISTS(
			SELECT 1 FROM jsonb_array_elements(COALESCE(
				(SELECT value FROM org_settings WHERE org_id=$1 AND key='shifts'),$3::jsonb
			)) shift WHERE shift->>'key'=$2
		)`, orgID, strings.TrimSpace(*key), string(defaultSettings["shifts"])).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return services.BadRequest("shift_key must reference a shift configured for the user's organization")
	}
	return nil
}
