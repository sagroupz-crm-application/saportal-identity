// Package handler — sales_approvals.go: validation for dynamic value bands.
package handler

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"identity/services"
)

type salesApprovalBand struct {
	MaxAmount    *float64 `json:"max_amount"`
	ApproverType string   `json:"approver_type"`
	ApproverRef  string   `json:"approver_ref,omitempty"`
	Label        string   `json:"label,omitempty"`
	Level        string   `json:"level,omitempty"` // read fallback only
}

func normalizeSalesBand(band salesApprovalBand) salesApprovalBand {
	if band.ApproverType == "" {
		band.ApproverType = band.Level
	}
	switch band.ApproverType {
	case "auto":
		band.ApproverType = "auto_approve"
	case "vertical_head":
		band.ApproverType, band.ApproverRef = "hierarchy_level", "manager"
	case "business_head":
		band.ApproverType, band.ApproverRef = "hierarchy_level", "director"
	}
	band.Level = ""
	band.ApproverRef = strings.TrimSpace(band.ApproverRef)
	band.Label = strings.TrimSpace(band.Label)
	return band
}

// validateSalesApprovalMatrix rejects malformed configuration and verifies all
// workspace references before the settings transaction begins.
func (h *Handler) validateSalesApprovalMatrix(r *http.Request, raw json.RawMessage) (json.RawMessage, error) {
	var bands []salesApprovalBand
	if err := json.Unmarshal(raw, &bands); err != nil || len(bands) == 0 || len(bands) > 50 {
		return nil, services.BadRequest("approval_matrix must contain 1-50 value bands")
	}
	lastUnlimited := false
	for index := range bands {
		band := normalizeSalesBand(bands[index])
		bands[index] = band
		if band.MaxAmount != nil && (*band.MaxAmount < 0 || *band.MaxAmount > 1e15) {
			return nil, services.BadRequest("approval band amounts must be between 0 and 1e15")
		}
		if lastUnlimited {
			return nil, services.BadRequest("only the final approval band may have no amount limit")
		}
		lastUnlimited = band.MaxAmount == nil
		if index > 0 && band.MaxAmount != nil && bands[index-1].MaxAmount != nil && *band.MaxAmount <= *bands[index-1].MaxAmount {
			return nil, services.BadRequest("approval band limits must be in ascending order")
		}
		switch band.ApproverType {
		case "auto_approve", "reporting_manager":
			if band.ApproverRef != "" {
				return nil, services.BadRequest("this approver type does not accept a reference")
			}
		case "role":
			if band.ApproverRef == "" || !h.validApproverReference(r, "role", band.ApproverRef) {
				return nil, services.BadRequest("select an active workspace role for every role approver")
			}
		case "person":
			if _, err := uuid.Parse(band.ApproverRef); err != nil || !h.validApproverReference(r, "person", band.ApproverRef) {
				return nil, services.BadRequest("select an active workspace user for every person approver")
			}
		case "org_unit_manager":
			if band.ApproverRef != "" && !h.validApproverReference(r, "org_unit", band.ApproverRef) {
				return nil, services.BadRequest("organization unit reference is invalid")
			}
		case "hierarchy_level":
			if band.ApproverRef == "" || !h.validApproverReference(r, "hierarchy_level", band.ApproverRef) {
				return nil, services.BadRequest("select an active hierarchy level for every hierarchy approver")
			}
		default:
			return nil, services.BadRequest("unsupported approver type")
		}
	}
	if bands[len(bands)-1].MaxAmount != nil {
		return nil, services.BadRequest("the final approval band must have no amount limit so every opportunity has an approval path")
	}
	return json.Marshal(bands)
}

func (h *Handler) validApproverReference(r *http.Request, kind, ref string) bool {
	p, _ := services.FromContext(r.Context())
	var valid bool
	var err error
	switch kind {
	case "role":
		err = h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM roles
			WHERE workspace_id=client_workspace_id($1) AND (id::text=$2 OR name=$2 OR base_role::text=$2))`, p.OrgID, ref).Scan(&valid)
	case "person":
		err = h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM users
			WHERE workspace_id=client_workspace_id($1) AND id::text=$2 AND is_active)`, p.OrgID, ref).Scan(&valid)
	case "org_unit":
		err = h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM organization_units
			WHERE workspace_id=client_workspace_id($1) AND (id::text=$2 OR code=$2) AND is_active)`, p.OrgID, ref).Scan(&valid)
	case "hierarchy_level":
		err = h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM hierarchy_levels
			WHERE workspace_id=client_workspace_id($1) AND (id::text=$2 OR code=$2) AND is_active)`, p.OrgID, ref).Scan(&valid)
	}
	return err == nil && valid
}
