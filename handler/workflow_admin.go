package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"identity/services"
)

type workflowDefinitionInput struct {
	Subject string              `json:"subject"`
	Name    string              `json:"name"`
	Steps   []workflowStepInput `json:"steps"`
}

func normalizeWorkflowDefinition(input *workflowDefinitionInput) error {
	input.Subject = strings.TrimSpace(input.Subject)
	input.Name = strings.TrimSpace(input.Name)
	if input.Subject == "" || input.Name == "" || len(input.Name) > 200 {
		return services.BadRequest("subject and a name of up to 200 characters are required")
	}
	if len(input.Steps) == 0 || len(input.Steps) > 100 {
		return services.BadRequest("a workflow requires 1–100 steps")
	}
	ids := map[string]bool{}
	orders := map[int]bool{}
	for i := range input.Steps {
		if input.Steps[i].ID == "" {
			input.Steps[i].ID = uuid.NewString()
		}
		if ids[input.Steps[i].ID] {
			return services.BadRequest("step IDs must be unique")
		}
		ids[input.Steps[i].ID] = true
		if orders[input.Steps[i].StepOrder] {
			return services.BadRequest("step_order values must be unique")
		}
		orders[input.Steps[i].StepOrder] = true
	}
	for _, step := range input.Steps {
		if err := validateWorkflowStep(step, ids); err != nil {
			return services.BadRequest(fmt.Sprintf("%s: %v", step.Label, err))
		}
	}
	return nil
}

func cloneWorkflowVersion(input workflowDefinitionInput) (workflowDefinitionInput, error) {
	out := input
	out.Steps = append([]workflowStepInput(nil), input.Steps...)
	ids := map[string]string{}
	for i := range out.Steps {
		ids[out.Steps[i].ID] = uuid.NewString()
	}
	for i := range out.Steps {
		if out.Steps[i].Type == "condition" {
			var config ConditionStepConfig
			if err := decodeWorkflowJSON(out.Steps[i].Config, &config); err != nil {
				return out, err
			}
			if config.IfTrue != "end" {
				config.IfTrue = ids[config.IfTrue]
			}
			if config.IfFalse != "end" {
				config.IfFalse = ids[config.IfFalse]
			}
			raw, err := json.Marshal(config)
			if err != nil {
				return out, err
			}
			out.Steps[i].Config = raw
		}
		out.Steps[i].ID = ids[out.Steps[i].ID]
	}
	return out, nil
}

func (h *Handler) ListWorkflowSubjects(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	workspaceID, err := h.workspaceForOrg(r.Context(), h.DB, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	rows, err := h.DB.Query(r.Context(), `SELECT subject,label,source_table FROM workflow_subjects WHERE workspace_id=$1 AND is_active ORDER BY label`, workspaceID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var subject, label string
		var source *string
		if err := rows.Scan(&subject, &label, &source); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"subject": subject, "label": label, "source_table": source})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *Handler) ListWorkflowDefinitions(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	subject := r.URL.Query().Get("subject")
	rows, err := h.DB.Query(r.Context(), `SELECT id,org_id,subject,name,version,status,created_by,created_at FROM workflow_definition
		WHERE org_id=$1 AND ($2='' OR subject=$2) ORDER BY subject,version DESC`, p.OrgID, subject)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	definitions := []workflowDefinition{}
	for rows.Next() {
		var definition workflowDefinition
		if err := rows.Scan(&definition.ID, &definition.OrgID, &definition.Subject, &definition.Name, &definition.Version, &definition.Status, &definition.CreatedBy, &definition.CreatedAt); err != nil {
			rows.Close()
			services.Error(w, r, err)
			return
		}
		definitions = append(definitions, definition)
	}
	rows.Close()
	out := []map[string]any{}
	for _, definition := range definitions {
		steps, err := loadWorkflowSteps(r.Context(), h.DB, definition.ID)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": definition.ID, "subject": definition.Subject, "name": definition.Name, "version": definition.Version,
			"status": definition.Status, "created_by": definition.CreatedBy, "created_at": definition.CreatedAt, "steps": steps})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

func insertWorkflowDefinition(ctx context.Context, q services.Querier, p services.Principal, input workflowDefinitionInput) (workflowDefinition, error) {
	var definition workflowDefinition
	err := q.QueryRow(ctx, `WITH ws AS (SELECT client_workspace_id($1) AS id)
		INSERT INTO workflow_definition(workspace_id,org_id,subject,name,version,created_by)
		SELECT ws.id,$1,$2,$3,COALESCE(max(wd.version),0)+1,$4 FROM ws LEFT JOIN workflow_definition wd ON wd.org_id=$1 AND wd.subject=$2
		GROUP BY ws.id RETURNING id,org_id,subject,name,version,status,created_by,created_at`, p.OrgID, input.Subject, input.Name, p.UserID).
		Scan(&definition.ID, &definition.OrgID, &definition.Subject, &definition.Name, &definition.Version, &definition.Status, &definition.CreatedBy, &definition.CreatedAt)
	if err != nil {
		return definition, err
	}
	for _, step := range input.Steps {
		if _, err := q.Exec(ctx, `INSERT INTO workflow_step(id,workspace_id,definition_id,step_order,type,label,config,is_active)
			SELECT $1,client_workspace_id($2),$3,$4,$5,$6,$7,$8`, step.ID, p.OrgID, definition.ID, step.StepOrder, step.Type, step.Label, step.Config, step.IsActive); err != nil {
			return definition, err
		}
	}
	return definition, nil
}

func (h *Handler) CreateWorkflowDefinition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var input workflowDefinitionInput
	if err := services.Decode(r, &input); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := normalizeWorkflowDefinition(&input); err != nil {
		services.Error(w, r, err)
		return
	}
	var definition workflowDefinition
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		workspaceID, err := h.workspaceForOrg(r.Context(), q, p.OrgID)
		if err != nil {
			return err
		}
		if _, err := h.workflowSubject(r.Context(), q, workspaceID, input.Subject); err != nil {
			return err
		}
		definition, err = insertWorkflowDefinition(r.Context(), q, p, input)
		if err != nil {
			return err
		}
		h.DB.Audit(r.Context(), p.OrgID, p.UserID, "workflow_definition", definition.ID, "create", "", "")
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusCreated, map[string]any{"data": definition})
}

func (h *Handler) PutWorkflowDefinition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid workflow definition ID"))
		return
	}
	var input workflowDefinitionInput
	if err := services.Decode(r, &input); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := normalizeWorkflowDefinition(&input); err != nil {
		services.Error(w, r, err)
		return
	}
	var result workflowDefinition
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		existing, err := loadWorkflowDefinition(r.Context(), q, p.OrgID, id)
		if err != nil {
			return services.NotFound("workflow definition not found")
		}
		if existing.Status == "archived" {
			return services.Conflict("archived definitions are read-only")
		}
		if existing.Status == "active" {
			versioned, err := cloneWorkflowVersion(input)
			if err != nil {
				return services.BadRequest(err.Error())
			}
			result, err = insertWorkflowDefinition(r.Context(), q, p, versioned)
			return err
		}
		result = existing
		if _, err := q.Exec(r.Context(), `UPDATE workflow_definition SET subject=$3,name=$4,updated_at=now() WHERE id=$1 AND org_id=$2 AND status='draft'`, id, p.OrgID, input.Subject, input.Name); err != nil {
			return err
		}
		if _, err := q.Exec(r.Context(), `DELETE FROM workflow_step WHERE definition_id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID); err != nil {
			return err
		}
		for _, step := range input.Steps {
			if _, err := q.Exec(r.Context(), `INSERT INTO workflow_step(id,workspace_id,definition_id,step_order,type,label,config,is_active)
				SELECT $1,client_workspace_id($2),$3,$4,$5,$6,$7,$8`, step.ID, p.OrgID, id, step.StepOrder, step.Type, step.Label, step.Config, step.IsActive); err != nil {
				return err
			}
		}
		result.Subject, result.Name = input.Subject, input.Name
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "workflow_definition", result.ID, "update", "", "")
	services.JSON(w, http.StatusOK, map[string]any{"data": result, "new_version": result.ID != id})
}

func (h *Handler) DeleteWorkflowDefinition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid workflow definition ID"))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM workflow_definition WHERE id=$1 AND org_id=$2 AND status='draft'`, id, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.Conflict("only an unused draft definition can be deleted"))
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "workflow_definition", id, "delete", "", "")
	services.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (h *Handler) ActivateWorkflowDefinition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid workflow definition ID"))
		return
	}
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		definition, err := loadWorkflowDefinition(r.Context(), q, p.OrgID, id)
		if err != nil {
			return services.NotFound("workflow definition not found")
		}
		if definition.Status == "archived" {
			return services.Conflict("an archived definition cannot be reactivated; create a new version")
		}
		steps, err := loadWorkflowSteps(r.Context(), q, id)
		if err != nil {
			return err
		}
		input := workflowDefinitionInput{Subject: definition.Subject, Name: definition.Name}
		for _, step := range steps {
			input.Steps = append(input.Steps, workflowStepInput{ID: step.ID.String(), StepOrder: step.StepOrder, Type: step.Type, Label: step.Label, Config: step.Config, IsActive: step.IsActive})
		}
		if err := normalizeWorkflowDefinition(&input); err != nil {
			return err
		}
		if _, err := q.Exec(r.Context(), `UPDATE workflow_definition SET status='archived',updated_at=now() WHERE org_id=$1 AND subject=$2 AND status='active' AND id<>$3`, p.OrgID, definition.Subject, id); err != nil {
			return err
		}
		tag, err := q.Exec(r.Context(), `UPDATE workflow_definition SET status='active',updated_at=now() WHERE id=$1 AND org_id=$2 AND status='draft'`, id, p.OrgID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 && definition.Status != "active" {
			return services.Conflict("definition could not be activated")
		}
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "workflow_definition", id, "activate", "", "")
	services.JSON(w, http.StatusOK, map[string]string{"status": "active"})
}

type simulateWorkflowInput struct {
	Record      map[string]any `json:"record"`
	RequesterID *uuid.UUID     `json:"requester_id,omitempty"`
}

func simulationUserNames(ctx context.Context, q services.Querier, workspaceID uuid.UUID, ids []uuid.UUID) ([]map[string]any, error) {
	out := []map[string]any{}
	for _, id := range uniqueWorkflowUsers(ids) {
		var name, email string
		if err := q.QueryRow(ctx, `SELECT name,email FROM users WHERE id=$1 AND workspace_id=$2`, id, workspaceID).Scan(&name, &email); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "name": name, "email": email})
	}
	return out, nil
}

func (h *Handler) SimulateWorkflowDefinition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid workflow definition ID"))
		return
	}
	var input simulateWorkflowInput
	if err := services.Decode(r, &input); err != nil {
		services.Error(w, r, err)
		return
	}
	if input.Record == nil {
		input.Record = map[string]any{}
	}
	requester := p.UserID
	if input.RequesterID != nil {
		requester = *input.RequesterID
	}
	var response map[string]any
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		definition, err := loadWorkflowDefinition(r.Context(), q, p.OrgID, id)
		if err != nil {
			return services.NotFound("workflow definition not found")
		}
		workspaceID, err := h.workspaceForOrg(r.Context(), q, p.OrgID)
		if err != nil {
			return err
		}
		steps, err := loadWorkflowSteps(r.Context(), q, id)
		if err != nil {
			return err
		}
		path := []map[string]any{}
		visited := map[string]int{}
		for index := 0; index >= 0 && index < len(steps) && visited[steps[index].ID.String()] < 2; {
			step := steps[index]
			visited[step.ID.String()]++
			entry := map[string]any{"step_id": step.ID, "label": step.Label, "type": step.Type, "status": "included"}
			if !step.IsActive {
				entry["status"] = "skipped"
				entry["reason"] = "inactive"
				path = append(path, entry)
				index++
				continue
			}
			jump := ""
			switch step.Type {
			case "approval":
				var config ApprovalStepConfig
				if err := decodeWorkflowJSON(step.Config, &config); err != nil {
					return err
				}
				matched, err := EvaluateCondition(config.Condition, input.Record)
				if err != nil {
					return err
				}
				if !matched {
					entry["status"], entry["reason"] = "skipped", "condition_false"
				} else {
					ids, resolveErr := resolveApprovers(r.Context(), q, workspaceID, requester, input.Record, config.Approver)
					if len(ids) == 0 && config.Fallback != nil {
						ids, resolveErr = resolveApprovers(r.Context(), q, workspaceID, requester, input.Record, *config.Fallback)
						entry["fallback"] = true
					}
					if resolveErr != nil {
						entry["resolution_error"] = resolveErr.Error()
					}
					users, err := simulationUserNames(r.Context(), q, workspaceID, ids)
					if err != nil {
						return err
					}
					entry["approvers"] = users
					entry["mode"] = config.Mode
				}
			case "parallel":
				var config ParallelStepConfig
				if err := decodeWorkflowJSON(step.Config, &config); err != nil {
					return err
				}
				entry["mode"] = config.Mode
				branches := []map[string]any{}
				for _, branch := range config.Steps {
					branchEntry := map[string]any{"key": branch.Key, "label": branch.Label, "mode": branch.Mode}
					matched, err := EvaluateCondition(branch.Condition, input.Record)
					if err != nil {
						return err
					}
					if !matched {
						branchEntry["status"] = "skipped"
					} else {
						ids, resolveErr := resolveApprovers(r.Context(), q, workspaceID, requester, input.Record, branch.Approver)
						if len(ids) == 0 && branch.Fallback != nil {
							ids, resolveErr = resolveApprovers(r.Context(), q, workspaceID, requester, input.Record, *branch.Fallback)
						}
						if resolveErr != nil {
							branchEntry["resolution_error"] = resolveErr.Error()
						}
						users, err := simulationUserNames(r.Context(), q, workspaceID, ids)
						if err != nil {
							return err
						}
						branchEntry["approvers"] = users
					}
					branches = append(branches, branchEntry)
				}
				entry["branches"] = branches
			case "condition":
				var config ConditionStepConfig
				if err := decodeWorkflowJSON(step.Config, &config); err != nil {
					return err
				}
				matched, err := EvaluateCondition(config.Condition, input.Record)
				if err != nil {
					return err
				}
				entry["matched"] = matched
				jump = config.IfFalse
				if matched {
					jump = config.IfTrue
				}
				entry["target"] = jump
			case "action":
				var config ActionStepConfig
				if err := decodeWorkflowJSON(step.Config, &config); err != nil {
					return err
				}
				entry["action"] = config.Action
			}
			path = append(path, entry)
			if jump != "" {
				if jump == "end" {
					break
				}
				next := -1
				for i := range steps {
					if steps[i].ID.String() == jump {
						next = i
					}
				}
				if next < 0 {
					return fmt.Errorf("simulation branch target not found")
				}
				index = next
			} else {
				index++
			}
		}
		response = map[string]any{"definition_id": definition.ID, "version": definition.Version, "status": definition.Status, "path": path}
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": response})
}
