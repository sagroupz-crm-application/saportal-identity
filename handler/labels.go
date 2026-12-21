// Package handler — labels.go: workspace-specific business terminology.
package handler

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"identity/services"
)

type labelValue struct {
	Singular string `json:"singular"`
	Plural   string `json:"plural"`
}

var defaultLabels = map[string]labelValue{
	"opportunity":       {Singular: "Opportunity", Plural: "Opportunities"},
	"customer":          {Singular: "Customer", Plural: "Customers"},
	"visit":             {Singular: "Visit", Plural: "Visits"},
	"segment":           {Singular: "Segment", Plural: "Segments"},
	"vertical":          {Singular: "Vertical", Plural: "Verticals"},
	"internal_division": {Singular: "Internal Division", Plural: "Internal Divisions"},
	"lead":              {Singular: "Lead", Plural: "Leads"},
	"manager":           {Singular: "Manager", Plural: "Managers"},
	"employee":          {Singular: "Employee", Plural: "Employees"},
	"claim":             {Singular: "Expense Claim", Plural: "Expense Claims"},
	"beat_plan":         {Singular: "Beat Plan", Plural: "Beat Plans"},
	"quotation":         {Singular: "Quote", Plural: "Quotes"},
	"product":           {Singular: "Product", Plural: "Product Master"},
	"order":             {Singular: "Order", Plural: "Orders"},
}

func labelKeys() []string {
	keys := make([]string, 0, len(defaultLabels))
	for key := range defaultLabels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// GetLabels returns a complete label map, including safe defaults for any
// definition missing from an older workspace.
func (h *Handler) GetLabels(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	out := make(map[string]labelValue, len(defaultLabels))
	for key, value := range defaultLabels {
		out[key] = value
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT key, singular, plural FROM workspace_labels
		WHERE workspace_id = client_workspace_id($1) ORDER BY key`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var value labelValue
		if err := rows.Scan(&key, &value.Singular, &value.Plural); err != nil {
			services.Error(w, r, err)
			return
		}
		if _, known := defaultLabels[key]; known {
			out[key] = value
		}
	}
	if err := rows.Err(); err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// PutLabels validates and atomically saves a complete or partial label map.
func (h *Handler) PutLabels(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		Labels map[string]labelValue `json:"labels"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if len(req.Labels) == 0 {
		services.Error(w, r, services.BadRequest("at least one label is required"))
		return
	}
	for key, value := range req.Labels {
		if _, known := defaultLabels[key]; !known {
			services.Error(w, r, services.BadRequest("unknown label key: "+key))
			return
		}
		value.Singular = strings.TrimSpace(value.Singular)
		value.Plural = strings.TrimSpace(value.Plural)
		if !validLabelText(value.Singular) || !validLabelText(value.Plural) {
			services.Error(w, r, services.BadRequest("singular and plural labels must contain 1-80 printable characters: "+key))
			return
		}
		req.Labels[key] = value
	}

	var oldJSON, newJSON []byte
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		old := map[string]labelValue{}
		rows, err := tx.Query(r.Context(), `
			SELECT key, singular, plural FROM workspace_labels
			WHERE workspace_id = client_workspace_id($1) AND key = ANY($2)
			FOR UPDATE`, p.OrgID, labelKeys())
		if err != nil {
			return err
		}
		for rows.Next() {
			var key string
			var value labelValue
			if err := rows.Scan(&key, &value.Singular, &value.Plural); err != nil {
				rows.Close()
				return err
			}
			old[key] = value
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		oldJSON, _ = json.Marshal(old)

		for _, key := range labelKeys() {
			value, changed := req.Labels[key]
			if !changed {
				continue
			}
			if _, err := tx.Exec(r.Context(), `
				INSERT INTO workspace_labels (workspace_id,key,singular,plural)
				VALUES (client_workspace_id($1),$2,$3,$4)
				ON CONFLICT (workspace_id,key) DO UPDATE SET
					singular=EXCLUDED.singular,plural=EXCLUDED.plural,updated_at=now()`,
				p.OrgID, key, value.Singular, value.Plural); err != nil {
				return err
			}
		}
		newJSON, _ = json.Marshal(req.Labels)
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	var workspaceID = p.OrgID // audit requires an entity UUID; use the owning root organization.
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "workspace_labels", workspaceID, "update", string(oldJSON), string(newJSON))
	services.JSON(w, http.StatusOK, map[string]any{"data": req.Labels})
}

func validLabelText(value string) bool {
	if value == "" || utf8.RuneCountInString(value) > 80 {
		return false
	}
	for _, char := range value {
		if char < 0x20 || char == 0x7f {
			return false
		}
	}
	return true
}
