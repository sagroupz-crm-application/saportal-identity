// Package handler — stages.go: workspace-scoped opportunity stage master.
package handler

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"identity/services"
)

type StageDTO struct {
	ID             uuid.UUID `json:"id"`
	Name           string    `json:"name"`
	Percentage     float64   `json:"percentage"`
	SortOrder      int       `json:"sort_order"`
	Outcome        string    `json:"outcome"`
	Colour         string    `json:"colour"`
	IsTerminal     bool      `json:"is_terminal"`
	RequiredFields []string  `json:"required_fields"`
	AllowedRoles   []string  `json:"allowed_roles"`
	IsActive       bool      `json:"is_active"`
	UsedCount      int       `json:"used_count"`
}

func (h *Handler) ListStageMaster(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `SELECT s.id,s.name,s.percentage,s.sort_order,s.outcome,s.colour,s.is_terminal,
		s.required_fields::text,s.allowed_roles::text,s.is_active,(SELECT count(*) FROM projects p WHERE p.stage_id=s.id)
		FROM stage_master s WHERE s.workspace_id=client_workspace_id($1) ORDER BY s.sort_order,s.percentage`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []StageDTO{}
	for rows.Next() {
		var s StageDTO
		var requiredRaw, allowedRaw string
		if err := rows.Scan(&s.ID, &s.Name, &s.Percentage, &s.SortOrder, &s.Outcome, &s.Colour, &s.IsTerminal, &requiredRaw, &allowedRaw, &s.IsActive, &s.UsedCount); err != nil {
			services.Error(w, r, err)
			return
		}
		s.RequiredFields, s.AllowedRoles = []string{}, []string{}
		if json.Unmarshal([]byte(requiredRaw), &s.RequiredFields) != nil || json.Unmarshal([]byte(allowedRaw), &s.AllowedRoles) != nil {
			services.Error(w, r, services.BadRequest("stage policy contains invalid JSON"))
			return
		}
		out = append(out, s)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

type stageRequest struct {
	Name           string    `json:"name"`
	Percentage     *float64  `json:"percentage"`
	SortOrder      *int      `json:"sort_order"`
	Outcome        *string   `json:"outcome"`
	Colour         *string   `json:"colour"`
	IsTerminal     *bool     `json:"is_terminal"`
	RequiredFields *[]string `json:"required_fields"`
	AllowedRoles   *[]string `json:"allowed_roles"`
	IsActive       *bool     `json:"is_active"`
}

var stageFieldKey = regexp.MustCompile(`^[a-z][a-z0-9_]{0,99}$`)
var stageColour = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
var builtInStageFields = map[string]bool{
	"name": true, "description": true, "target_value": true, "customer_org_id": true,
	"salesperson_id": true, "tentative_close_date": true, "closed_amount": true,
	"segment_id": true, "vertical_id": true,
}

func validOutcome(outcome string) bool {
	switch outcome {
	case "open", "won", "lost", "on_hold", "cancelled":
		return true
	default:
		return false
	}
}

func (h *Handler) validateStagePolicy(r *http.Request, req *stageRequest) error {
	if req.Percentage != nil && (*req.Percentage < 0 || *req.Percentage > 100) {
		return services.BadRequest("default probability must be between 0 and 100")
	}
	if req.SortOrder != nil && *req.SortOrder < 0 {
		return services.BadRequest("sort order cannot be negative")
	}
	if req.Outcome != nil && *req.Outcome != "" && !validOutcome(*req.Outcome) {
		return services.BadRequest("outcome must be open, won, lost, on_hold or cancelled")
	}
	if req.Colour != nil {
		*req.Colour = strings.TrimSpace(*req.Colour)
		if !stageColour.MatchString(*req.Colour) {
			return services.BadRequest("colour must be a six-digit hex value such as #2563eb")
		}
	}
	if req.RequiredFields != nil {
		if len(*req.RequiredFields) > 50 {
			return services.BadRequest("a stage can require at most 50 fields")
		}
		seen := map[string]bool{}
		for index := range *req.RequiredFields {
			key := strings.TrimSpace((*req.RequiredFields)[index])
			(*req.RequiredFields)[index] = key
			if !stageFieldKey.MatchString(key) || seen[key] {
				return services.BadRequest("required field keys must be unique snake_case values")
			}
			seen[key] = true
			if !builtInStageFields[key] {
				p, _ := services.FromContext(r.Context())
				var exists bool
				if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM field_definitions
					WHERE workspace_id=client_workspace_id($1) AND entity IN ('opportunity','project') AND name=$2)`, p.OrgID, key).Scan(&exists); err != nil || !exists {
					return services.BadRequest("required field is not an opportunity or configured custom field: " + key)
				}
			}
		}
	}
	if req.AllowedRoles != nil {
		if len(*req.AllowedRoles) > 50 {
			return services.BadRequest("a stage can have at most 50 allowed roles")
		}
		seen := map[string]bool{}
		for index := range *req.AllowedRoles {
			ref := strings.TrimSpace((*req.AllowedRoles)[index])
			(*req.AllowedRoles)[index] = ref
			if ref == "" || seen[ref] || !h.validApproverReference(r, "role", ref) {
				return services.BadRequest("allowed roles must be unique roles from this workspace")
			}
			seen[ref] = true
		}
	}
	return nil
}

func stageJSON(values *[]string) any {
	if values == nil {
		return nil
	}
	raw, _ := json.Marshal(values)
	return string(raw)
}

func terminalDefault(outcome string) bool {
	return outcome == "won" || outcome == "lost" || outcome == "cancelled"
}

func (h *Handler) CreateStageMaster(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req stageRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || req.Percentage == nil {
		services.Error(w, r, services.BadRequest("name and default probability are required"))
		return
	}
	if err := h.validateStagePolicy(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	outcome, colour, order := "open", "#2563eb", 0
	if req.Outcome != nil && *req.Outcome != "" {
		outcome = *req.Outcome
	}
	if req.Colour != nil {
		colour = *req.Colour
	}
	if req.SortOrder != nil {
		order = *req.SortOrder
	}
	terminal := terminalDefault(outcome)
	if req.IsTerminal != nil {
		terminal = *req.IsTerminal
	}
	required, allowed := "[]", "[]"
	if req.RequiredFields != nil {
		required = stageJSON(req.RequiredFields).(string)
	}
	if req.AllowedRoles != nil {
		allowed = stageJSON(req.AllowedRoles).(string)
	}
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `INSERT INTO stage_master(workspace_id,name,percentage,sort_order,outcome,colour,is_terminal,required_fields,allowed_roles)
		VALUES(client_workspace_id($1),$2,$3,$4,$5,$6,$7,$8::jsonb,$9::jsonb) RETURNING id`,
		p.OrgID, req.Name, *req.Percentage, order, outcome, colour, terminal, required, allowed).Scan(&id)
	if err != nil {
		if strings.Contains(err.Error(), "stage_master_workspace_name_key") {
			services.Error(w, r, services.Conflict("a stage with this name already exists"))
			return
		}
		services.Error(w, r, err)
		return
	}
	changes, _ := json.Marshal(req)
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "stage_master", id, "create", "", string(changes))
	services.JSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (h *Handler) loadStageSnapshot(r *http.Request, id string, orgID uuid.UUID) (StageDTO, error) {
	var old StageDTO
	var requiredRaw, allowedRaw string
	err := h.DB.QueryRow(r.Context(), `SELECT s.id,s.name,s.percentage,s.sort_order,s.outcome,s.colour,s.is_terminal,
		s.required_fields::text,s.allowed_roles::text,s.is_active,(SELECT count(*) FROM projects p WHERE p.stage_id=s.id)
		FROM stage_master s WHERE s.id=$1 AND s.workspace_id=client_workspace_id($2)`, id, orgID).
		Scan(&old.ID, &old.Name, &old.Percentage, &old.SortOrder, &old.Outcome, &old.Colour, &old.IsTerminal, &requiredRaw, &allowedRaw, &old.IsActive, &old.UsedCount)
	if err != nil {
		return old, err
	}
	old.RequiredFields, old.AllowedRoles = []string{}, []string{}
	_ = json.Unmarshal([]byte(requiredRaw), &old.RequiredFields)
	_ = json.Unmarshal([]byte(allowedRaw), &old.AllowedRoles)
	return old, nil
}

func (h *Handler) UpdateStageMaster(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	old, oldErr := h.loadStageSnapshot(r, id, p.OrgID)
	if oldErr != nil {
		services.Error(w, r, services.NotFound("stage not found"))
		return
	}
	var req stageRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if err := h.validateStagePolicy(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	tag, err := h.DB.Exec(r.Context(), `UPDATE stage_master SET name=COALESCE(NULLIF($2,''),name),
		percentage=COALESCE($3,percentage),sort_order=COALESCE($4,sort_order),outcome=COALESCE(NULLIF($5,''),outcome),
		colour=COALESCE($7,colour),is_terminal=COALESCE($8,CASE WHEN $5 IS NULL OR $5='' THEN is_terminal WHEN $5 IN ('won','lost','cancelled') THEN true ELSE false END),
		required_fields=COALESCE($9::jsonb,required_fields),allowed_roles=COALESCE($10::jsonb,allowed_roles),
		is_active=COALESCE($6,is_active),updated_at=now() WHERE id=$1 AND workspace_id=client_workspace_id($11)`,
		id, req.Name, req.Percentage, req.SortOrder, req.Outcome, req.IsActive, req.Colour, req.IsTerminal, stageJSON(req.RequiredFields), stageJSON(req.AllowedRoles), p.OrgID)
	if err != nil {
		if strings.Contains(err.Error(), "stage_master_workspace_name_key") {
			services.Error(w, r, services.Conflict("a stage with this name already exists"))
			return
		}
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("stage not found"))
		return
	}
	oldJSON, _ := json.Marshal(old)
	changes, _ := json.Marshal(req)
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "stage_master", old.ID, "update", string(oldJSON), string(changes))
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (h *Handler) DeleteStageMaster(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	old, err := h.loadStageSnapshot(r, id, p.OrgID)
	if err != nil {
		services.Error(w, r, services.NotFound("stage not found"))
		return
	}
	if old.UsedCount > 0 {
		services.Error(w, r, services.Conflict("stage is used by opportunities — deactivate it instead"))
		return
	}
	if _, err = h.DB.Exec(r.Context(), `DELETE FROM stage_master WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID); err != nil {
		services.Error(w, r, err)
		return
	}
	oldJSON, _ := json.Marshal(old)
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "stage_master", old.ID, "delete", string(oldJSON), "")
	services.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
