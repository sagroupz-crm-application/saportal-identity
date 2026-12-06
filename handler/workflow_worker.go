package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"identity/services"
)

// RunWorkflowWorker is safe to run in every identity replica. Discovery is only
// a hint; each item is locked and its current state/due time is rechecked in an
// OrgTx before any transition.
func (h *Handler) RunWorkflowWorker(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	h.ProcessWorkflowWorkQueue(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.ProcessWorkflowWorkQueue(ctx)
		}
	}
}

func (h *Handler) ProcessWorkflowWorkQueue(ctx context.Context) {
	pending, err := h.DB.Query(ctx, `SELECT id,org_id FROM workflow_pending_instances()`)
	if err != nil {
		slog.Error("workflow pending queue discovery failed", "err", err)
	} else {
		for pending.Next() {
			var id, orgID uuid.UUID
			if err := pending.Scan(&id, &orgID); err == nil {
				h.processPendingWorkflow(ctx, orgID, id)
			}
		}
		pending.Close()
	}
	due, err := h.DB.Query(ctx, `SELECT id,org_id FROM workflow_due_tasks()`)
	if err != nil {
		slog.Error("workflow SLA queue discovery failed", "err", err)
		return
	}
	defer due.Close()
	for due.Next() {
		var id, orgID uuid.UUID
		if err := due.Scan(&id, &orgID); err == nil {
			h.processWorkflowSLA(ctx, orgID, id)
		}
	}
}

func (h *Handler) processPendingWorkflow(ctx context.Context, orgID, id uuid.UUID) {
	err := h.DB.OrgTx(ctx, orgID, uuid.Nil, func(q services.Querier) error {
		instance, err := loadWorkflowInstance(ctx, q, orgID, id, true)
		if err != nil {
			return err
		}
		if instance.State != "pending" || instance.CurrentStepID != nil {
			return nil
		}
		subject, err := h.workflowSubject(ctx, q, instance.WorkspaceID, instance.Subject)
		if err != nil {
			return err
		}
		if subject.SourceTable != nil {
			record, err := loadWorkflowRecord(ctx, q, subject, instance.RecordID)
			if err != nil {
				return err
			}
			instance.Snapshot = record
			raw, _ := json.Marshal(record)
			if _, err := q.Exec(ctx, `UPDATE workflow_instance SET record_snapshot=$3,updated_at=now() WHERE id=$1 AND org_id=$2`, instance.ID, orgID, string(raw)); err != nil {
				return err
			}
		}
		if err := workflowEvent(ctx, q, instance, "instance.started", uuid.Nil, map[string]any{"definition_id": instance.DefinitionID, "version": instance.DefinitionVersion}); err != nil {
			return err
		}
		return h.advanceWorkflow(ctx, q, instance, uuid.Nil, false)
	})
	if err != nil {
		slog.Error("workflow instance start failed", "instance", id, "err", err)
	}
}

func (h *Handler) processWorkflowSLA(ctx context.Context, orgID, taskID uuid.UUID) {
	err := h.DB.OrgTx(ctx, orgID, uuid.Nil, func(q services.Querier) error {
		var task workflowSLATask
		if err := q.QueryRow(ctx, `SELECT id,instance_id,step_id,assignee_id,branch_key,branch_mode,status,due_at,attempt FROM workflow_task WHERE id=$1 AND org_id=$2 FOR UPDATE`, taskID, orgID).
			Scan(&task.ID, &task.InstanceID, &task.StepID, &task.AssigneeID, &task.BranchKey, &task.BranchMode, &task.Status, &task.DueAt, &task.Attempt); err != nil {
			return err
		}
		if task.Status != "open" || task.DueAt == nil || h.now().Before(*task.DueAt) {
			return nil
		}
		instance, err := loadWorkflowInstance(ctx, q, orgID, task.InstanceID, true)
		if err != nil {
			return err
		}
		if instance.State != "pending" && instance.State != "escalated" {
			return nil
		}
		steps, err := loadWorkflowSteps(ctx, q, instance.DefinitionID)
		if err != nil {
			return err
		}
		step := stepByID(steps, task.StepID.String())
		if step == nil {
			return nil
		}
		config, _, err := taskApprovalConfig(*step, task.BranchKey)
		if err != nil {
			return err
		}
		action := config.OnSLABreach
		if action == "" {
			action = "remind"
		}
		switch action {
		case "remind":
			next := h.now().Add(24 * time.Hour)
			if config.SLAHours > 0 {
				next = h.now().Add(time.Duration(config.SLAHours) * time.Hour)
			}
			if _, err := q.Exec(ctx, `UPDATE workflow_task SET last_reminded_at=now(),due_at=$2 WHERE id=$1 AND status='open'`, task.ID, next); err != nil {
				return err
			}
			if err := workflowNotify(ctx, q, instance.OrgID, task.AssigneeID, instance.ID, "Approval overdue: "+step.Label, "The configured approval SLA has elapsed."); err != nil {
				return err
			}
			return workflowEvent(ctx, q, instance, "sla.reminded", uuid.Nil, map[string]any{"task_id": task.ID, "step_id": step.ID})
		case "auto_reject":
			if _, err := q.Exec(ctx, `UPDATE workflow_task SET status='rejected',decided_at=now(),comment='Automatically rejected after SLA breach' WHERE id=$1 AND status='open'`, task.ID); err != nil {
				return err
			}
			if err := workflowEvent(ctx, q, instance, "sla.auto_rejected", uuid.Nil, map[string]any{"task_id": task.ID, "step_id": step.ID}); err != nil {
				return err
			}
			return h.finishWorkflow(ctx, q, instance, "rejected", uuid.Nil, "Automatically rejected after SLA breach")
		case "auto_approve":
			if instance.RequesterID == task.AssigneeID && !config.AllowSelfApprove {
				return nil
			}
			if _, err := q.Exec(ctx, `UPDATE workflow_task SET status='approved',decided_at=now(),comment='Automatically approved after SLA breach' WHERE id=$1 AND status='open'`, task.ID); err != nil {
				return err
			}
			if err := workflowEvent(ctx, q, instance, "sla.auto_approved", uuid.Nil, map[string]any{"task_id": task.ID, "step_id": step.ID}); err != nil {
				return err
			}
			complete := true
			if step.Type == "approval" && config.Mode == "all" {
				var open int
				if err := q.QueryRow(ctx, `SELECT count(*) FROM workflow_task WHERE instance_id=$1 AND step_id=$2 AND attempt=$3 AND status='open'`, instance.ID, step.ID, instance.Attempt).Scan(&open); err != nil {
					return err
				}
				complete = open == 0
			} else if step.Type == "parallel" {
				var parallel ParallelStepConfig
				if err := decodeWorkflowJSON(step.Config, &parallel); err != nil {
					return err
				}
				branchComplete, err := parallelBranchComplete(ctx, q, instance, step.ID, task.BranchKey, config.Mode)
				if err != nil {
					return err
				}
				if parallel.Mode == "any_one" {
					complete = branchComplete
				} else {
					complete, err = parallelAllComplete(ctx, q, instance, *step, parallel)
					if err != nil {
						return err
					}
				}
			}
			if !complete {
				return nil
			}
			if err := closeCurrentWorkflowTasks(ctx, q, instance, task.ID); err != nil {
				return err
			}
			return h.advanceWorkflow(ctx, q, instance, uuid.Nil, false)
		case "escalate":
			if config.EscalateTo == nil {
				return nil
			}
			ids, err := resolveApprovers(ctx, q, instance.WorkspaceID, instance.RequesterID, instance.Snapshot, *config.EscalateTo)
			if err != nil || len(ids) == 0 {
				return err
			}
			if _, err := q.Exec(ctx, `UPDATE workflow_task SET status='delegated',decided_at=now() WHERE id=$1 AND status='open'`, task.ID); err != nil {
				return err
			}
			for _, approverID := range uniqueWorkflowUsers(ids) {
				assignee := approverID
				delegate, err := activeDelegate(ctx, q, instance.WorkspaceID, approverID, instance.Subject, h.now())
				if err != nil {
					return err
				}
				if delegate != uuid.Nil {
					assignee = delegate
				}
				if assignee == instance.RequesterID && !config.AllowSelfApprove {
					continue
				}
				var due *time.Time
				if config.SLAHours > 0 {
					value := h.now().Add(time.Duration(config.SLAHours) * time.Hour)
					due = &value
				}
				if _, err := q.Exec(ctx, `INSERT INTO workflow_task(workspace_id,org_id,instance_id,step_id,assignee_id,delegated_from,branch_key,branch_mode,due_at,attempt)
					VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, instance.WorkspaceID, orgID, instance.ID, step.ID, assignee, task.AssigneeID, task.BranchKey, task.BranchMode, due, instance.Attempt); err != nil {
					return err
				}
				if err := workflowNotify(ctx, q, orgID, assignee, instance.ID, "Escalated approval: "+step.Label, "An overdue approval has been escalated to you."); err != nil {
					return err
				}
			}
			if _, err := q.Exec(ctx, `UPDATE workflow_instance SET state='escalated',updated_at=now() WHERE id=$1`, instance.ID); err != nil {
				return err
			}
			return workflowEvent(ctx, q, instance, "sla.escalated", uuid.Nil, map[string]any{"task_id": task.ID, "step_id": step.ID})
		}
		return nil
	})
	if err != nil {
		slog.Error("workflow SLA processing failed", "task", taskID, "err", err)
	}
}

type workflowSLATask struct {
	ID         uuid.UUID
	InstanceID uuid.UUID
	StepID     uuid.UUID
	AssigneeID uuid.UUID
	BranchKey  string
	BranchMode string
	Status     string
	DueAt      *time.Time
	Attempt    int
}
