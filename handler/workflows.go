// Package handler — workflows.go: workspace-scoped executable approval chains.
package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"identity/services"
)

func (h *Handler) ListWorkflowRules(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rt := r.URL.Query().Get("request_type")
	rows, err := h.DB.Query(r.Context(), `SELECT wr.id,wr.request_type,wr.step_order,wr.approver_type,wr.approver_role,
		wr.approver_user_id,u.name,wr.unit_id,ou.name,wr.min_amount,wr.label,wr.is_active
		FROM workflow_rules wr LEFT JOIN users u ON u.id=wr.approver_user_id LEFT JOIN organization_units ou ON ou.id=wr.unit_id
		WHERE wr.org_id=$1 AND ($2::text='' OR wr.request_type=$2) ORDER BY wr.request_type,wr.step_order`, p.OrgID, rt)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, uid, unitID *uuid.UUID
		var requestType, approverType, label string
		var step int
		var role, userName, unitName *string
		var min *float64
		var active bool
		var ruleID uuid.UUID
		if err := rows.Scan(&ruleID, &requestType, &step, &approverType, &role, &uid, &userName, &unitID, &unitName, &min, &label, &active); err != nil {
			services.Error(w, r, err)
			return
		}
		id = &ruleID
		out = append(out, map[string]any{"id": id, "request_type": requestType, "step_order": step, "approver_type": approverType, "approver_role": role, "approver_user_id": uid, "approver_name": userName, "unit_id": unitID, "unit_name": unitName, "min_amount": min, "label": label, "is_active": active})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

type workflowRequest struct {
	RequestType    string     `json:"request_type"`
	StepOrder      *int       `json:"step_order"`
	ApproverType   string     `json:"approver_type"`
	ApproverRole   *string    `json:"approver_role"`
	ApproverUserID *uuid.UUID `json:"approver_user_id"`
	UnitID         *uuid.UUID `json:"unit_id"`
	MinAmount      *float64   `json:"min_amount"`
	Label          string     `json:"label"`
	IsActive       *bool      `json:"is_active"`
}

func validWorkflow(req workflowRequest) string {
	switch req.RequestType {
	case "", "opportunity", "claim", "leave", "travel", "timesheet":
	default:
		return "request_type must be opportunity|claim|leave|travel|timesheet"
	}
	typ := req.ApproverType
	if typ == "" {
		typ = "role"
		if req.ApproverUserID != nil {
			typ = "user"
		}
	}
	switch typ {
	case "role":
		if req.ApproverRole == nil || strings.TrimSpace(*req.ApproverRole) == "" {
			return "approver_role is required for a role step"
		}
	case "user":
		if req.ApproverUserID == nil || *req.ApproverUserID == uuid.Nil {
			return "approver_user_id is required for a user step"
		}
	case "manager":
		// Resolved from the request owner's reporting manager at runtime.
	case "unit_manager":
		if req.UnitID != nil && *req.UnitID == uuid.Nil {
			return "unit_id must be a valid organization unit"
		}
	default:
		return "invalid approver_type"
	}
	if req.StepOrder != nil && *req.StepOrder < 1 {
		return "step_order must be positive"
	}
	if req.MinAmount != nil && *req.MinAmount < 0 {
		return "min_amount cannot be negative"
	}
	return ""
}
func (h *Handler) CreateWorkflowRule(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req workflowRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.RequestType == "" {
		req.RequestType = "opportunity"
	}
	if msg := validWorkflow(req); msg != "" {
		services.Error(w, r, services.BadRequest(msg))
		return
	}
	step := 1
	if req.StepOrder != nil && *req.StepOrder > 0 {
		step = *req.StepOrder
	}
	typ := req.ApproverType
	if typ == "" {
		typ = "role"
		if req.ApproverUserID != nil {
			typ = "user"
		}
	}
	role := ""
	if req.ApproverRole != nil {
		role = *req.ApproverRole
	}
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `INSERT INTO workflow_rules(workspace_id,org_id,request_type,step_order,approver_type,approver_role,approver_user_id,unit_id,min_amount,label)
		SELECT client_workspace_id($1),$1,$2,$3,$4,NULLIF($5,''),$6::uuid,$7::uuid,$8,$9
		WHERE ($6::uuid IS NULL OR EXISTS(SELECT 1 FROM users u WHERE u.id=$6::uuid AND u.workspace_id=client_workspace_id($1)))
		  AND ($7::uuid IS NULL OR EXISTS(SELECT 1 FROM organization_units ou WHERE ou.id=$7::uuid AND ou.workspace_id=client_workspace_id($1))) RETURNING id`,
		p.OrgID, req.RequestType, step, typ, role, req.ApproverUserID, req.UnitID, req.MinAmount, req.Label).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			services.Error(w, r, services.BadRequest("invalid approver or workflow rule"))
			return
		}
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "workflow_rule", id, "create", "", "")
	services.JSON(w, http.StatusCreated, map[string]any{"id": id})
}
func (h *Handler) PatchWorkflowRule(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req workflowRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	id := services.IDFromPath(r, "id")
	var merged workflowRequest
	if err := h.DB.QueryRow(r.Context(), `SELECT request_type,approver_type,approver_role,approver_user_id,unit_id
		FROM workflow_rules WHERE id=$1 AND org_id=$2`, id, p.OrgID).
		Scan(&merged.RequestType, &merged.ApproverType, &merged.ApproverRole, &merged.ApproverUserID, &merged.UnitID); err != nil {
		services.Error(w, r, services.NotFound("workflow rule not found"))
		return
	}
	if req.ApproverType != "" {
		merged.ApproverType = req.ApproverType
	}
	if req.ApproverRole != nil {
		merged.ApproverRole = req.ApproverRole
	}
	if req.ApproverUserID != nil {
		merged.ApproverUserID = req.ApproverUserID
	}
	if req.UnitID != nil {
		merged.UnitID = req.UnitID
	}
	merged.StepOrder, merged.MinAmount = req.StepOrder, req.MinAmount
	if msg := validWorkflow(merged); msg != "" {
		services.Error(w, r, services.BadRequest(msg))
		return
	}
	// References belonging to the previous approver type must not survive a
	// type change and later influence execution.
	switch merged.ApproverType {
	case "role":
		merged.ApproverUserID, merged.UnitID = nil, nil
	case "user":
		merged.ApproverRole, merged.UnitID = nil, nil
	case "manager":
		merged.ApproverRole, merged.ApproverUserID, merged.UnitID = nil, nil, nil
	case "unit_manager":
		merged.ApproverRole, merged.ApproverUserID = nil, nil
	}
	role := ""
	if merged.ApproverRole != nil {
		role = *merged.ApproverRole
	}
	tag, err := h.DB.Exec(r.Context(), `UPDATE workflow_rules wr SET step_order=COALESCE($3,step_order),min_amount=COALESCE($4,min_amount),
		label=COALESCE(NULLIF($5,''),label),is_active=COALESCE($6,is_active),approver_type=$7,
		approver_role=NULLIF($8,''),approver_user_id=$9,unit_id=$10
		WHERE wr.id=$1 AND wr.org_id=$2
		  AND ($9 IS NULL OR EXISTS(SELECT 1 FROM users u WHERE u.id=$9 AND u.workspace_id=wr.workspace_id))
		  AND ($10 IS NULL OR EXISTS(SELECT 1 FROM organization_units ou WHERE ou.id=$10 AND ou.workspace_id=wr.workspace_id))`,
		id, p.OrgID, req.StepOrder, req.MinAmount, req.Label, req.IsActive, merged.ApproverType, role, merged.ApproverUserID, merged.UnitID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("workflow rule not found or invalid workspace reference"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}
func (h *Handler) DeleteWorkflowRule(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM workflow_rules WHERE id=$1 AND org_id=$2`, services.IDFromPath(r, "id"), p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("workflow rule not found"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
func nullIfEmptyStr(s string) *string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return &s
}
