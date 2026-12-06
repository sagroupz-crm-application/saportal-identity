package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"identity/services"
)

type automationRun struct {
	ID           uuid.UUID
	EventID      uuid.UUID
	RuleID       uuid.UUID
	WorkspaceID  uuid.UUID
	OrgID        uuid.UUID
	EventName    string
	Subject      string
	RecordID     uuid.UUID
	RequesterID  *uuid.UUID
	Payload      map[string]any
	Status       string
	AttemptCount int
	MaxAttempts  int
	NextRunAt    time.Time
	RuleName     string
	RuleActive   bool
	Conditions   json.RawMessage
	Actions      json.RawMessage
}

func (r automationRun) requester() uuid.UUID {
	if r.RequesterID == nil {
		return uuid.Nil
	}
	return *r.RequesterID
}

func (r automationRun) workflowInstance() workflowInstance {
	return workflowInstance{ID: r.ID, WorkspaceID: r.WorkspaceID, OrgID: r.OrgID, Subject: r.Subject,
		RecordID: r.RecordID, RequesterID: r.requester(), Snapshot: r.Payload, State: "automation", Attempt: r.AttemptCount + 1}
}

// RunAutomationWorker is replica-safe: discovery is only a hint and each run is
// locked and rechecked inside OrgTx before any action or webhook is attempted.
func (h *Handler) RunAutomationWorker(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	h.ProcessAutomationQueue(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.ProcessAutomationQueue(ctx)
		}
	}
}

func (h *Handler) ProcessAutomationQueue(ctx context.Context) {
	rows, err := h.DB.Query(ctx, `SELECT id,org_id FROM automation_due_runs()`)
	if err != nil {
		slog.Error("automation queue discovery failed", "err", err)
		return
	}
	type queueItem struct{ id, orgID uuid.UUID }
	items := []queueItem{}
	for rows.Next() {
		var item queueItem
		if err := rows.Scan(&item.id, &item.orgID); err == nil {
			items = append(items, item)
		}
	}
	rows.Close()
	for _, item := range items {
		h.processAutomationRun(ctx, item.orgID, item.id)
	}
}

func loadAutomationRun(ctx context.Context, q services.Querier, orgID, id uuid.UUID) (automationRun, error) {
	var run automationRun
	var payload json.RawMessage
	err := q.QueryRow(ctx, `SELECT l.id,l.event_id,l.rule_id,l.workspace_id,l.org_id,l.event_name,l.subject,l.record_id,l.requester_id,l.payload,
		l.status,l.attempt_count,l.max_attempts,l.next_run_at,r.name,r.is_active,r.conditions,r.actions
		FROM automation_run_log l JOIN automation_rule r ON r.id=l.rule_id
		WHERE l.id=$1 AND l.org_id=$2 AND l.workspace_id=client_workspace_id($2) FOR UPDATE OF l`, id, orgID).
		Scan(&run.ID, &run.EventID, &run.RuleID, &run.WorkspaceID, &run.OrgID, &run.EventName, &run.Subject, &run.RecordID, &run.RequesterID, &payload,
			&run.Status, &run.AttemptCount, &run.MaxAttempts, &run.NextRunAt, &run.RuleName, &run.RuleActive, &run.Conditions, &run.Actions)
	if err == nil {
		err = json.Unmarshal(payload, &run.Payload)
	}
	return run, err
}

func (h *Handler) processAutomationRun(ctx context.Context, orgID, id uuid.UUID) {
	err := h.DB.OrgTx(ctx, orgID, uuid.Nil, func(q services.Querier) error {
		run, err := loadAutomationRun(ctx, q, orgID, id)
		if err != nil {
			return err
		}
		if (run.Status != "queued" && run.Status != "retrying") || h.now().Before(run.NextRunAt) {
			return nil
		}
		finalStatus := "succeeded"
		if !run.RuleActive {
			finalStatus = "skipped"
		} else {
			var condition Condition
			if err := decodeWorkflowJSON(run.Conditions, &condition); err != nil {
				return err
			}
			matched, err := EvaluateCondition(condition, run.Payload)
			if err != nil {
				return err
			}
			if !matched {
				finalStatus = "skipped"
			} else {
				var actions []automationAction
				if err := decodeWorkflowJSON(run.Actions, &actions); err != nil {
					return err
				}
				for _, action := range actions {
					if err := validateAutomationAction(action); err != nil {
						return err
					}
					if err := h.executeAutomationAction(ctx, q, &run, action); err != nil {
						return fmt.Errorf("%s action failed: %w", action.Action, err)
					}
				}
			}
		}
		_, err = q.Exec(ctx, `UPDATE automation_run_log SET status=$3,attempt_count=attempt_count+1,last_run_at=now(),completed_at=now(),next_run_at=now(),last_error=NULL,updated_at=now()
			WHERE id=$1 AND org_id=$2 AND status IN ('queued','retrying')`, run.ID, orgID, finalStatus)
		return err
	})
	if err != nil {
		if recordErr := h.recordAutomationFailure(ctx, orgID, id, err); recordErr != nil {
			slog.Error("automation failure logging failed", "run", id, "err", recordErr)
		}
		slog.Error("automation run failed", "run", id, "err", err)
	}
}

func automationSignature(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func automationBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := 2 * time.Second
	for i := 1; i < attempt; i++ {
		delay *= 2
		if delay >= 5*time.Minute {
			return 5 * time.Minute
		}
	}
	if delay > 5*time.Minute {
		return 5 * time.Minute
	}
	return delay
}

func (h *Handler) recordAutomationFailure(ctx context.Context, orgID, id uuid.UUID, actionErr error) error {
	return h.DB.OrgTx(ctx, orgID, uuid.Nil, func(q services.Querier) error {
		var attempts, maxAttempts int
		var status string
		if err := q.QueryRow(ctx, `SELECT attempt_count,max_attempts,status FROM automation_run_log WHERE id=$1 AND org_id=$2 FOR UPDATE`, id, orgID).Scan(&attempts, &maxAttempts, &status); err != nil {
			return err
		}
		if status != "queued" && status != "retrying" {
			return nil
		}
		attempts++
		nextStatus := "retrying"
		nextRun := h.now().Add(automationBackoff(attempts))
		var completedAt *time.Time
		if attempts >= maxAttempts {
			nextStatus = "failed"
			value := h.now()
			completedAt = &value
			nextRun = value
		}
		message := actionErr.Error()
		if len(message) > 2000 {
			message = message[:2000]
		}
		_, err := q.Exec(ctx, `UPDATE automation_run_log SET status=$3,attempt_count=$4,next_run_at=$5,last_run_at=now(),completed_at=$6,last_error=$7,updated_at=now()
			WHERE id=$1 AND org_id=$2 AND status IN ('queued','retrying')`, id, orgID, nextStatus, attempts, nextRun, completedAt, message)
		return err
	})
}

func (h *Handler) executeAutomationAction(ctx context.Context, q services.Querier, run *automationRun, action automationAction) error {
	switch action.Action {
	case "notify":
		var config automationNotifyConfig
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		ids := []uuid.UUID{run.requester()}
		if config.Recipient != nil {
			resolved, err := resolveApprovers(ctx, q, run.WorkspaceID, run.requester(), run.Payload, *config.Recipient)
			if err != nil {
				return err
			}
			ids = resolved
		}
		for _, userID := range uniqueWorkflowUsers(ids) {
			if userID == uuid.Nil {
				return fmt.Errorf("notification recipient could not be resolved")
			}
			if _, err := q.Exec(ctx, `INSERT INTO notifications(org_id,user_id,kind,title,body) VALUES($1,$2,'automation',$3,$4)`, run.OrgID, userID, config.Title, config.Body); err != nil {
				return err
			}
		}
		return nil
	case "update_field":
		var config automationUpdateConfig
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		instance := run.workflowInstance()
		if err := h.executeWorkflowUpdate(ctx, q, instance, config.Field, config.Value); err != nil {
			return err
		}
		run.Payload[config.Field] = config.Value
		return nil
	case "create_task":
		var config automationTaskConfig
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		ids, err := resolveApprovers(ctx, q, run.WorkspaceID, run.requester(), run.Payload, config.Assignee)
		if err != nil {
			return err
		}
		if len(uniqueWorkflowUsers(ids)) == 0 {
			return fmt.Errorf("task assignee could not be resolved")
		}
		body := fmt.Sprintf("Automation rule %s created this task for %s record %s.", run.RuleName, run.EventName, run.RecordID)
		if config.DueHours > 0 {
			body += fmt.Sprintf(" Due by %s.", h.now().Add(time.Duration(config.DueHours)*time.Hour).Format(time.RFC3339))
		}
		for _, userID := range uniqueWorkflowUsers(ids) {
			if _, err := q.Exec(ctx, `INSERT INTO notifications(org_id,user_id,kind,title,body) VALUES($1,$2,'task',$3,$4)`, run.OrgID, userID, config.Title, body); err != nil {
				return err
			}
		}
		return nil
	case "assign_user":
		var config automationAssignConfig
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		ids, err := resolveApprovers(ctx, q, run.WorkspaceID, run.requester(), run.Payload, config.Assignee)
		if err != nil {
			return err
		}
		ids = uniqueWorkflowUsers(ids)
		if len(ids) != 1 {
			return fmt.Errorf("assign_user requires exactly one resolved active user")
		}
		instance := run.workflowInstance()
		if err := h.executeWorkflowUpdate(ctx, q, instance, config.Field, ids[0].String()); err != nil {
			return err
		}
		run.Payload[config.Field] = ids[0].String()
		return nil
	case "webhook":
		return h.executeAutomationWebhook(ctx, q, *run, action.Config)
	default:
		return fmt.Errorf("unsupported automation action %q", action.Action)
	}
}

func (h *Handler) executeAutomationWebhook(ctx context.Context, q services.Querier, run automationRun, raw json.RawMessage) error {
	var config automationWebhookConfig
	if err := decodeWorkflowJSON(raw, &config); err != nil {
		return err
	}
	if err := validateAutomationWebhook(config); err != nil {
		return err
	}
	parsed, _ := url.Parse(config.URL)
	var settings json.RawMessage
	if err := q.QueryRow(ctx, `SELECT settings FROM client_workspaces WHERE id=$1`, run.WorkspaceID).Scan(&settings); err != nil {
		return err
	}
	var values map[string]any
	_ = json.Unmarshal(settings, &values)
	allowed := false
	if list, ok := values["webhook_allowlist"].([]any); ok {
		for _, item := range list {
			if strings.EqualFold(fmt.Sprint(item), parsed.Hostname()) {
				allowed = true
				break
			}
		}
	}
	if !allowed {
		return fmt.Errorf("webhook host is not in the workspace allowlist")
	}
	secret := os.Getenv(config.SecretEnv)
	if secret == "" {
		return fmt.Errorf("webhook signing environment variable is not configured")
	}
	body, err := json.Marshal(map[string]any{"event_id": run.EventID, "event": run.EventName, "subject": run.Subject, "record_id": run.RecordID, "data": run.Payload})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, config.URL, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-SA-Signature", automationSignature(secret, body))
	req.Header.Set("X-SA-Event", run.EventName)
	req.Header.Set("X-SA-Delivery", run.ID.String())
	client := h.WebhookClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("webhook returned status %d", response.StatusCode)
	}
	return nil
}
