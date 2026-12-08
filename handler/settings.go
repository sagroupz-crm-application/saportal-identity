// Package handler — settings.go: per-organization dynamic configuration.
// Keys are JSON values; GET merges stored rows over built-in defaults so
// callers always receive a complete, valid configuration.
package handler

import (
	"encoding/json"
	"net/http"

	"identity/services"
)

// Defaults applied under stored values. Keep in sync with migration 0025.
var defaultSettings = map[string]json.RawMessage{
	"approval_matrix": json.RawMessage(`[
		{"max_amount": 300000, "approver_type": "auto_approve", "label": "Auto approve"},
		{"max_amount": 500000, "approver_type": "hierarchy_level", "approver_ref": "manager", "label": "Vertical head"},
		{"max_amount": null, "approver_type": "hierarchy_level", "approver_ref": "director", "label": "Business head"}
	]`),
	"sla_window_hours": json.RawMessage(`48`),
	"attendance_modes": json.RawMessage(`[
		{"key": "office",     "label": "Office",         "needs_approval": false},
		{"key": "wfh",        "label": "Work from home", "needs_approval": true},
		{"key": "site_visit", "label": "Site visit",     "needs_approval": true},
		{"key": "od",         "label": "On duty (OD)",   "needs_approval": true}
	]`),
	"visit_modes": json.RawMessage(`[
		{"key": "direct",   "label": "Direct visit"},
		{"key": "in_house", "label": "In house"},
		{"key": "call",     "label": "Call"},
		{"key": "mail",     "label": "Mail"}
	]`),
	"vehicle_types": json.RawMessage(`[
		{"key": "two_wheeler", "label": "Two wheeler"},
		{"key": "car",         "label": "Car"}
	]`),
	"expense_types": json.RawMessage(`[
		{"key": "travel",  "label": "Local travel"},
		{"key": "toll",    "label": "Toll"},
		{"key": "parking", "label": "Parking"},
		{"key": "meal",    "label": "Meal"},
		{"key": "flight",  "label": "Flight"},
		{"key": "train",   "label": "Train"},
		{"key": "bus",     "label": "Bus"},
		{"key": "hotel",   "label": "Hotel"},
		{"key": "food",    "label": "Food"},
		{"key": "other",   "label": "Other"}
	]`),
	"leave_sessions": json.RawMessage(`[
		{"key": "full",        "label": "Full day"},
		{"key": "first_half",  "label": "First half"},
		{"key": "second_half", "label": "Second half"}
	]`),
	"work_week":            json.RawMessage(`{"working_days":[1,2,3,4,5,6],"timezone":"Asia/Kolkata","week_starts_on":1}`),
	"shifts":               json.RawMessage(`[{"key":"general","label":"General","start":"09:00","end":"18:00","grace_minutes":15,"break_minutes":60,"min_full_day_hours":8,"min_half_day_hours":4}]`),
	"timesheet_policy":     json.RawMessage(`{"min_hours_per_day":0,"max_hours_per_day":24,"allow_future":false,"allow_overlap":false,"require_description":true,"approval_required":true}`),
	"opportunity_defaults": json.RawMessage(`{"prefix":"O","company_code":"SA","default_stage":"","currency":"INR","allow_support_salespeople":true}`),
	"discount_tiers": json.RawMessage(`[
		{"above_pct": 5,  "approver_role": "lead",    "label": "Team lead"},
		{"above_pct": 10, "approver_role": "manager", "label": "Manager"}
	]`),
}

// GetSettings returns the merged configuration for the caller's org.
func (h *Handler) GetSettings(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	out := map[string]json.RawMessage{}
	for k, v := range defaultSettings {
		out[k] = v
	}
	rows, err := h.DB.Query(r.Context(),
		`SELECT key, value::text FROM org_settings WHERE org_id = $1`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			services.Error(w, r, err)
			return
		}
		out[k] = json.RawMessage(v)
		if k == "approval_matrix" {
			var bands []salesApprovalBand
			if json.Unmarshal([]byte(v), &bands) == nil {
				for index := range bands {
					bands[index] = normalizeSalesBand(bands[index])
				}
				if normalized, marshalErr := json.Marshal(bands); marshalErr == nil {
					out[k] = normalized
				}
			}
		}
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// PutSettings upserts one or more keys. Only admin-tier roles may change
// configuration; unknown keys are accepted (forward-compatible).
func (h *Handler) PutSettings(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req map[string]json.RawMessage
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if len(req) == 0 {
		services.Error(w, r, services.BadRequest("empty settings payload"))
		return
	}
	for k, v := range req {
		if !json.Valid(v) {
			services.Error(w, r, services.BadRequest("invalid JSON for key "+k))
			return
		}
		if k == "approval_matrix" {
			normalized, err := h.validateSalesApprovalMatrix(r, v)
			if err != nil {
				services.Error(w, r, err)
				return
			}
			req[k] = normalized
		}
	}
	for k, v := range req {
		if _, err := h.DB.Exec(r.Context(), `
			INSERT INTO org_settings (org_id, key, value, updated_by) VALUES ($1,$2,$3,$4)
			ON CONFLICT (org_id, key) DO UPDATE SET value = $3, updated_at = now(), updated_by = $4`,
			p.OrgID, k, string(v), p.UserID); err != nil {
			services.Error(w, r, err)
			return
		}
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}
