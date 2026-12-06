package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"identity/services"
)

type startWorkflowInput struct {
	Subject  string         `json:"subject"`
	RecordID uuid.UUID      `json:"record_id"`
	Record   map[string]any `json:"record,omitempty"`
}

func (h *Handler) StartWorkflowInstance(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var input startWorkflowInput
	if err := services.Decode(r, &input); err != nil {
		services.Error(w, r, err)
		return
	}
	if input.RecordID == uuid.Nil {
		services.Error(w, r, services.BadRequest("record_id is required"))
		return
	}
	var instance workflowInstance
	fallback := false
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		workspaceID, err := h.workspaceForOrg(r.Context(), q, p.OrgID)
		if err != nil {
			return err
		}
		subject, err := h.workflowSubject(r.Context(), q, workspaceID, input.Subject)
		if err != nil {
			return err
		}
		record := input.Record
		if subject.SourceTable != nil {
			record, err = loadWorkflowRecord(r.Context(), q, subject, input.RecordID)
			if err != nil {
				return err
			}
		} else if record == nil {
			return services.BadRequest("record is required for a snapshot-only subject")
		}
		requester := requesterFromRecord(subject, record, p.UserID)
		var definition workflowDefinition
		err = q.QueryRow(r.Context(), `SELECT id,org_id,subject,name,version,status,created_by,created_at FROM workflow_definition WHERE org_id=$1 AND subject=$2 AND status='active'`, p.OrgID, input.Subject).
			Scan(&definition.ID, &definition.OrgID, &definition.Subject, &definition.Name, &definition.Version, &definition.Status, &definition.CreatedBy, &definition.CreatedAt)
		if err == pgx.ErrNoRows {
			fallback = true
			return nil
		}
		if err != nil {
			return err
		}
		raw, _ := json.Marshal(record)
		err = q.QueryRow(r.Context(), `INSERT INTO workflow_instance(workspace_id,org_id,subject,record_id,definition_id,definition_version,requester_id,record_snapshot)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`, workspaceID, p.OrgID, input.Subject, input.RecordID, definition.ID, definition.Version, requester, string(raw)).Scan(&instance.ID)
		if err != nil {
			if strings.Contains(err.Error(), "workflow_one_open_instance") {
				return services.Conflict("an open workflow instance already exists for this record")
			}
			return err
		}
		instance.WorkspaceID, instance.OrgID, instance.Subject, instance.RecordID = workspaceID, p.OrgID, input.Subject, input.RecordID
		instance.DefinitionID, instance.DefinitionVersion, instance.RequesterID = definition.ID, definition.Version, requester
		instance.Snapshot, instance.State, instance.Attempt = record, "pending", 1
		if err := workflowEvent(r.Context(), q, instance, "instance.started", p.UserID, map[string]any{"definition_id": definition.ID, "version": definition.Version}); err != nil {
			return err
		}
		return h.advanceWorkflow(r.Context(), q, instance, p.UserID, false)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if fallback {
		services.JSON(w, http.StatusOK, map[string]any{"data": nil, "fallback": "legacy"})
		return
	}
	services.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": instance.ID, "subject": input.Subject, "record_id": input.RecordID}})
}

func (h *Handler) MyWorkflowInstances(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `SELECT i.id,i.subject,i.record_id,i.state,i.definition_version,i.attempt,i.started_at,i.updated_at,d.name
		FROM workflow_instance i JOIN workflow_definition d ON d.id=i.definition_id
		WHERE i.requester_id=$1 AND i.workspace_id=client_workspace_id($2)
		ORDER BY i.updated_at DESC LIMIT 200`, p.UserID, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, recordID uuid.UUID
		var subject, state, name string
		var version, attempt int
		var started, updated time.Time
		if err := rows.Scan(&id, &subject, &recordID, &state, &version, &attempt, &started, &updated, &name); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": id, "subject": subject, "record_id": recordID, "state": state,
			"definition_version": version, "definition_name": name, "attempt": attempt, "started_at": started, "updated_at": updated})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *Handler) MyWorkflowTasks(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `SELECT t.id,t.instance_id,t.step_id,t.status,t.due_at,t.decided_at,t.comment,t.branch_key,t.delegated_from,
		s.label,i.subject,i.record_id,i.state,i.requester_id,u.name,d.name
		FROM workflow_task t JOIN workflow_instance i ON i.id=t.instance_id JOIN workflow_step s ON s.id=t.step_id
		JOIN users u ON u.id=i.requester_id LEFT JOIN users d ON d.id=t.delegated_from
		WHERE t.assignee_id=$1 AND t.workspace_id=client_workspace_id($2) AND ($3='' OR t.status=$3)
		ORDER BY CASE WHEN t.status='open' THEN 0 ELSE 1 END,t.due_at NULLS LAST,t.created_at DESC LIMIT 200`, p.UserID, p.OrgID, r.URL.Query().Get("status"))
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, instanceID, stepID, recordID, requester uuid.UUID
		var status, branch, label, subject, state, requesterName string
		var comment, delegatedName *string
		var dueAt, decidedAt *time.Time
		var delegated *uuid.UUID
		if err := rows.Scan(&id, &instanceID, &stepID, &status, &dueAt, &decidedAt, &comment, &branch, &delegated, &label, &subject, &recordID, &state, &requester, &requesterName, &delegatedName); err != nil {
			services.Error(w, r, err)
			return
		}
		slaState := "not_set"
		if dueAt != nil {
			slaState = "on_time"
			if time.Now().After(*dueAt) && status == "open" {
				slaState = "overdue"
			}
		}
		out = append(out, map[string]any{"id": id, "instance_id": instanceID, "step_id": stepID, "status": status, "due_at": dueAt, "decided_at": decidedAt,
			"comment": comment, "branch_key": branch, "delegated_from": delegated, "delegated_from_name": delegatedName, "step_label": label,
			"subject": subject, "record_id": recordID, "instance_state": state, "requester_id": requester, "requester_name": requesterName, "sla_state": slaState})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

type workflowDecisionInput struct {
	Action  string `json:"action"`
	Comment string `json:"comment,omitempty"`
}

func taskApprovalConfig(step workflowStep, branchKey string) (ApprovalStepConfig, string, error) {
	if step.Type == "approval" {
		var config ApprovalStepConfig
		err := decodeWorkflowJSON(step.Config, &config)
		return config, config.Mode, err
	}
	var parallel ParallelStepConfig
	if err := decodeWorkflowJSON(step.Config, &parallel); err != nil {
		return ApprovalStepConfig{}, "", err
	}
	for _, branch := range parallel.Steps {
		if branch.Key == branchKey {
			return branch.ApprovalStepConfig, parallel.Mode, nil
		}
	}
	return ApprovalStepConfig{}, "", fmt.Errorf("task branch is not present in the pinned step")
}

func closeCurrentWorkflowTasks(ctx context.Context, q services.Querier, instance workflowInstance, except uuid.UUID) error {
	_, err := q.Exec(ctx, `UPDATE workflow_task SET status='skipped',decided_at=now() WHERE instance_id=$1 AND step_id=$2 AND attempt=$3 AND status='open' AND id<>$4`, instance.ID, instance.CurrentStepID, instance.Attempt, except)
	return err
}

func parallelBranchComplete(ctx context.Context, q services.Querier, instance workflowInstance, stepID uuid.UUID, branchKey, branchMode string) (bool, error) {
	var open, approved int
	if err := q.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='open'),count(*) FILTER (WHERE status='approved') FROM workflow_task
		WHERE instance_id=$1 AND step_id=$2 AND attempt=$3 AND branch_key=$4`, instance.ID, stepID, instance.Attempt, branchKey).Scan(&open, &approved); err != nil {
		return false, err
	}
	if branchMode == "all" {
		return open == 0 && approved > 0, nil
	}
	return approved > 0, nil
}

func parallelAllComplete(ctx context.Context, q services.Querier, instance workflowInstance, step workflowStep, config ParallelStepConfig) (bool, error) {
	for _, branch := range config.Steps {
		matched, err := EvaluateCondition(branch.Condition, instance.Snapshot)
		if err != nil {
			return false, err
		}
		if !matched {
			continue
		}
		complete, err := parallelBranchComplete(ctx, q, instance, step.ID, branch.Key, branch.Mode)
		if err != nil || !complete {
			return false, err
		}
	}
	return true, nil
}

func (h *Handler) DecideWorkflowTask(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	taskID, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid task ID"))
		return
	}
	var input workflowDecisionInput
	if err := services.Decode(r, &input); err != nil {
		services.Error(w, r, err)
		return
	}
	if input.Action != "approve" && input.Action != "reject" && input.Action != "send_back" {
		services.Error(w, r, services.BadRequest("action must be approve, reject or send_back"))
		return
	}
	if (input.Action == "reject" || input.Action == "send_back") && strings.TrimSpace(input.Comment) == "" {
		services.Error(w, r, services.BadRequest("comment is required for rejection or send-back"))
		return
	}
	var taskOrg uuid.UUID
	if err := h.DB.QueryRow(r.Context(), `SELECT org_id FROM workflow_task WHERE id=$1 AND assignee_id=$2 AND workspace_id=client_workspace_id($3)`, taskID, p.UserID, p.OrgID).Scan(&taskOrg); err != nil {
		services.Error(w, r, services.NotFound("open task not found for the current assignee"))
		return
	}
	var resultingState string
	err = h.DB.OrgTx(r.Context(), taskOrg, p.UserID, func(q services.Querier) error {
		var instanceID, stepID uuid.UUID
		var branchKey, taskStatus string
		if err := q.QueryRow(r.Context(), `SELECT instance_id,step_id,branch_key,status FROM workflow_task WHERE id=$1 AND org_id=$2 AND assignee_id=$3 FOR UPDATE`, taskID, taskOrg, p.UserID).
			Scan(&instanceID, &stepID, &branchKey, &taskStatus); err != nil {
			return services.NotFound("task not found")
		}
		if taskStatus != "open" {
			return services.Conflict("task has already been decided")
		}
		instance, err := loadWorkflowInstance(r.Context(), q, taskOrg, instanceID, true)
		if err != nil {
			return err
		}
		if instance.CurrentStepID == nil || *instance.CurrentStepID != stepID || (instance.State != "pending" && instance.State != "escalated") {
			return services.Conflict("task is not at the active workflow step")
		}
		steps, err := loadWorkflowSteps(r.Context(), q, instance.DefinitionID)
		if err != nil {
			return err
		}
		step := stepByID(steps, stepID.String())
		if step == nil {
			return fmt.Errorf("pinned step is unavailable")
		}
		approval, parallelMode, err := taskApprovalConfig(*step, branchKey)
		if err != nil {
			return err
		}
		if instance.RequesterID == p.UserID && !approval.AllowSelfApprove {
			return services.Forbidden("requesters cannot approve their own request")
		}
		if input.Action == "send_back" && !approval.AllowSendBack {
			return services.Forbidden("send-back is disabled for this step")
		}
		status := map[string]string{"approve": "approved", "reject": "rejected", "send_back": "sent_back"}[input.Action]
		if _, err := q.Exec(r.Context(), `UPDATE workflow_task SET status=$4,decided_at=now(),comment=$5 WHERE id=$1 AND org_id=$2 AND assignee_id=$3 AND status='open'`, taskID, taskOrg, p.UserID, status, input.Comment); err != nil {
			return err
		}
		if err := workflowEvent(r.Context(), q, instance, "task."+status, p.UserID, map[string]any{"task_id": taskID, "step_id": stepID, "comment": input.Comment}); err != nil {
			return err
		}
		if err := workflowNotify(r.Context(), q, instance.OrgID, instance.RequesterID, instance.ID, "Workflow decision: "+status, step.Label+": "+input.Comment); err != nil {
			return err
		}
		switch input.Action {
		case "reject":
			resultingState = "rejected"
			return h.finishWorkflow(r.Context(), q, instance, "rejected", p.UserID, input.Comment)
		case "send_back":
			resultingState = "sent_back"
			if _, err := q.Exec(r.Context(), `UPDATE workflow_task SET status='sent_back',decided_at=now() WHERE instance_id=$1 AND step_id=$2 AND attempt=$3 AND status='open'`, instance.ID, stepID, instance.Attempt); err != nil {
				return err
			}
			if _, err := q.Exec(r.Context(), `UPDATE workflow_instance SET state='sent_back',updated_at=now() WHERE id=$1`, instance.ID); err != nil {
				return err
			}
			if err := h.updateSubjectState(r.Context(), q, instance, "sent_back"); err != nil {
				return err
			}
			return workflowEvent(r.Context(), q, instance, "instance.sent_back", p.UserID, map[string]any{"step_id": stepID, "comment": input.Comment})
		}
		complete := false
		if step.Type == "parallel" {
			branchComplete, err := parallelBranchComplete(r.Context(), q, instance, stepID, branchKey, approval.Mode)
			if err != nil {
				return err
			}
			if parallelMode == "any_one" {
				complete = branchComplete
			} else {
				var config ParallelStepConfig
				if err := decodeWorkflowJSON(step.Config, &config); err != nil {
					return err
				}
				complete, err = parallelAllComplete(r.Context(), q, instance, *step, config)
				if err != nil {
					return err
				}
			}
		} else if approval.Mode == "any_one" {
			complete = true
		} else {
			var open int
			if err := q.QueryRow(r.Context(), `SELECT count(*) FROM workflow_task WHERE instance_id=$1 AND step_id=$2 AND attempt=$3 AND status='open'`, instance.ID, stepID, instance.Attempt).Scan(&open); err != nil {
				return err
			}
			complete = open == 0
		}
		if !complete {
			resultingState = "pending"
			return nil
		}
		if err := closeCurrentWorkflowTasks(r.Context(), q, instance, taskID); err != nil {
			return err
		}
		if err := workflowEvent(r.Context(), q, instance, "step.completed", p.UserID, map[string]any{"step_id": stepID}); err != nil {
			return err
		}
		instance.State = "pending"
		if err := h.advanceWorkflow(r.Context(), q, instance, p.UserID, false); err != nil {
			return err
		}
		resultingState = "advanced"
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": resultingState})
}

func (h *Handler) WithdrawWorkflowInstance(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid instance ID"))
		return
	}
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		instance, err := loadWorkflowInstance(r.Context(), q, p.OrgID, id, true)
		if err != nil {
			return services.NotFound("workflow instance not found")
		}
		if instance.RequesterID != p.UserID {
			return services.Forbidden("only the requester can withdraw this workflow")
		}
		if instance.State != "pending" && instance.State != "sent_back" && instance.State != "escalated" {
			return services.Conflict("only an open workflow can be withdrawn")
		}
		return h.finishWorkflow(r.Context(), q, instance, "withdrawn", p.UserID, "")
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "withdrawn"})
}

func (h *Handler) ResubmitWorkflowInstance(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid instance ID"))
		return
	}
	var input struct {
		Record map[string]any `json:"record,omitempty"`
	}
	if err := services.Decode(r, &input); err != nil {
		services.Error(w, r, err)
		return
	}
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		instance, err := loadWorkflowInstance(r.Context(), q, p.OrgID, id, true)
		if err != nil {
			return services.NotFound("workflow instance not found")
		}
		if instance.RequesterID != p.UserID {
			return services.Forbidden("only the requester can resubmit this workflow")
		}
		if instance.State != "sent_back" || instance.CurrentStepID == nil {
			return services.Conflict("only a sent-back workflow can be resubmitted")
		}
		subject, err := h.workflowSubject(r.Context(), q, instance.WorkspaceID, instance.Subject)
		if err != nil {
			return err
		}
		if subject.SourceTable != nil {
			instance.Snapshot, err = loadWorkflowRecord(r.Context(), q, subject, instance.RecordID)
		} else if input.Record != nil {
			instance.Snapshot = input.Record
		}
		if err != nil {
			return err
		}
		raw, _ := json.Marshal(instance.Snapshot)
		instance.Attempt++
		if _, err := q.Exec(r.Context(), `UPDATE workflow_instance SET state='pending',record_snapshot=$3,attempt=$4,updated_at=now(),completed_at=NULL WHERE id=$1 AND org_id=$2`, instance.ID, instance.OrgID, string(raw), instance.Attempt); err != nil {
			return err
		}
		instance.State = "pending"
		if err := workflowEvent(r.Context(), q, instance, "instance.resubmitted", p.UserID, map[string]any{"step_id": instance.CurrentStepID, "attempt": instance.Attempt}); err != nil {
			return err
		}
		return h.advanceWorkflow(r.Context(), q, instance, p.UserID, true)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "resubmitted"})
}

func (h *Handler) canViewWorkflow(r *http.Request, instance workflowInstance) (bool, error) {
	p, _ := services.FromContext(r.Context())
	if instance.RequesterID == p.UserID {
		return true, nil
	}
	allowed, err := h.DB.HasPermission(r.Context(), p, "workflows.view")
	if allowed || err != nil {
		return allowed, err
	}
	var participant bool
	err = h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM workflow_task WHERE instance_id=$1 AND (assignee_id=$2 OR delegated_from=$2))`, instance.ID, p.UserID).Scan(&participant)
	return participant, err
}

func (h *Handler) WorkflowInstanceHistory(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid instance ID"))
		return
	}
	instance, err := loadWorkflowInstance(r.Context(), h.DB, p.OrgID, id, false)
	if err != nil {
		services.Error(w, r, services.NotFound("workflow instance not found"))
		return
	}
	allowed, err := h.canViewWorkflow(r, instance)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if !allowed {
		services.Error(w, r, services.Forbidden("not a workflow participant"))
		return
	}
	events, err := h.DB.Query(r.Context(), `SELECT e.id,e.event_type,e.actor_id,u.name,e.payload,e.created_at FROM workflow_event e LEFT JOIN users u ON u.id=e.actor_id WHERE e.instance_id=$1 ORDER BY e.created_at,e.id`, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	eventOut := []map[string]any{}
	for events.Next() {
		var eventID uuid.UUID
		var eventType string
		var actor *uuid.UUID
		var name *string
		var payload json.RawMessage
		var at time.Time
		if err := events.Scan(&eventID, &eventType, &actor, &name, &payload, &at); err != nil {
			events.Close()
			services.Error(w, r, err)
			return
		}
		eventOut = append(eventOut, map[string]any{"id": eventID, "event_type": eventType, "actor_id": actor, "actor_name": name, "payload": payload, "created_at": at})
	}
	events.Close()
	tasks, err := h.DB.Query(r.Context(), `SELECT t.id,t.step_id,s.label,t.assignee_id,u.name,t.delegated_from,d.name,t.branch_key,t.status,t.due_at,t.decided_at,t.comment,t.attempt
		FROM workflow_task t JOIN workflow_step s ON s.id=t.step_id JOIN users u ON u.id=t.assignee_id LEFT JOIN users d ON d.id=t.delegated_from
		WHERE t.instance_id=$1 ORDER BY t.created_at,t.id`, id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	taskOut := []map[string]any{}
	for tasks.Next() {
		var taskID, stepID, assignee uuid.UUID
		var delegated *uuid.UUID
		var label, branch, status, assigneeName string
		var delegatedName, comment *string
		var due, decided *time.Time
		var attempt int
		if err := tasks.Scan(&taskID, &stepID, &label, &assignee, &assigneeName, &delegated, &delegatedName, &branch, &status, &due, &decided, &comment, &attempt); err != nil {
			tasks.Close()
			services.Error(w, r, err)
			return
		}
		taskOut = append(taskOut, map[string]any{"id": taskID, "step_id": stepID, "step_label": label, "assignee_id": assignee, "assignee_name": assigneeName,
			"delegated_from": delegated, "delegated_from_name": delegatedName, "branch_key": branch, "status": status, "due_at": due, "decided_at": decided, "comment": comment, "attempt": attempt})
	}
	tasks.Close()
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"instance": map[string]any{"id": instance.ID, "subject": instance.Subject, "record_id": instance.RecordID,
		"definition_id": instance.DefinitionID, "definition_version": instance.DefinitionVersion, "requester_id": instance.RequesterID, "state": instance.State, "attempt": instance.Attempt}, "events": eventOut, "tasks": taskOut}})
}

type delegationInput struct {
	DelegatorID *uuid.UUID `json:"delegator_id,omitempty"`
	DelegateID  uuid.UUID  `json:"delegate_id"`
	FromDate    string     `json:"from_date"`
	ToDate      string     `json:"to_date"`
	Subjects    []string   `json:"subjects"`
	IsActive    *bool      `json:"is_active,omitempty"`
}

func (h *Handler) ListApprovalDelegations(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	admin, err := h.DB.HasPermission(r.Context(), p, "workflows.view")
	if err != nil {
		services.Error(w, r, err)
		return
	}
	rows, err := h.DB.Query(r.Context(), `SELECT d.id,d.delegator_id,u.name,d.delegate_id,v.name,d.from_date,d.to_date,d.subjects,d.is_active,d.created_at
		FROM approval_delegation d JOIN users u ON u.id=d.delegator_id JOIN users v ON v.id=d.delegate_id
		WHERE d.workspace_id=client_workspace_id($1) AND ($2 OR d.delegator_id=$3 OR d.delegate_id=$3) ORDER BY d.created_at DESC`, p.OrgID, admin, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, delegator, delegate uuid.UUID
		var from, to time.Time
		var subjects []string
		var active bool
		var at time.Time
		var delegatorName, delegateName string
		if err := rows.Scan(&id, &delegator, &delegatorName, &delegate, &delegateName, &from, &to, &subjects, &active, &at); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": id, "delegator_id": delegator, "delegator_name": delegatorName, "delegate_id": delegate, "delegate_name": delegateName,
			"from_date": from.Format("2006-01-02"), "to_date": to.Format("2006-01-02"), "subjects": subjects, "is_active": active, "created_at": at})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *Handler) CreateApprovalDelegation(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var input delegationInput
	if err := services.Decode(r, &input); err != nil {
		services.Error(w, r, err)
		return
	}
	delegator := p.UserID
	if input.DelegatorID != nil {
		delegator = *input.DelegatorID
	}
	if delegator != p.UserID {
		allowed, err := h.DB.HasPermission(r.Context(), p, "workflows.create")
		if err != nil || !allowed {
			services.Error(w, r, services.Forbidden("administrator permission is required to delegate for another user"))
			return
		}
	}
	from, err := time.Parse("2006-01-02", input.FromDate)
	if err != nil {
		services.Error(w, r, services.BadRequest("from_date must be YYYY-MM-DD"))
		return
	}
	to, err := time.Parse("2006-01-02", input.ToDate)
	if err != nil || to.Before(from) {
		services.Error(w, r, services.BadRequest("to_date must be on or after from_date"))
		return
	}
	if delegator == input.DelegateID {
		services.Error(w, r, services.BadRequest("delegator and delegate must be different"))
		return
	}
	active := true
	if input.IsActive != nil {
		active = *input.IsActive
	}
	var id uuid.UUID
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		workspaceID, err := h.workspaceForOrg(r.Context(), q, p.OrgID)
		if err != nil {
			return err
		}
		for _, subject := range input.Subjects {
			if _, err := h.workflowSubject(r.Context(), q, workspaceID, subject); err != nil {
				return err
			}
		}
		return q.QueryRow(r.Context(), `INSERT INTO approval_delegation(workspace_id,delegator_id,delegate_id,from_date,to_date,subjects,is_active)
			SELECT $1,$2,$3,$4,$5,$6,$7 FROM users u,users d WHERE u.id=$2 AND d.id=$3 AND u.workspace_id=$1 AND d.workspace_id=$1 AND u.is_active AND d.is_active RETURNING id`,
			workspaceID, delegator, input.DelegateID, from, to, input.Subjects, active).Scan(&id)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "approval_delegation", id, "create", "", "")
	services.JSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (h *Handler) UpdateApprovalDelegation(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid delegation ID"))
		return
	}
	var input struct {
		IsActive *bool `json:"is_active"`
	}
	if err := services.Decode(r, &input); err != nil || input.IsActive == nil {
		services.Error(w, r, services.BadRequest("is_active is required"))
		return
	}
	admin, err := h.DB.HasPermission(r.Context(), p, "workflows.edit")
	if err != nil {
		services.Error(w, r, err)
		return
	}
	tag, err := h.DB.Exec(r.Context(), `UPDATE approval_delegation SET is_active=$4 WHERE id=$1 AND workspace_id=client_workspace_id($2) AND ($3 OR delegator_id=$5)`, id, p.OrgID, admin, *input.IsActive, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("delegation not found or not editable"))
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "approval_delegation", id, "update", "", "")
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}
