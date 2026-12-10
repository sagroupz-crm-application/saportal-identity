package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"identity/services"
)

type automationAction struct {
	Action string          `json:"action"`
	Config json.RawMessage `json:"config"`
}

type automationRuleInput struct {
	Name         string             `json:"name"`
	TriggerEvent string             `json:"trigger_event"`
	Conditions   Condition          `json:"conditions"`
	Actions      []automationAction `json:"actions"`
	IsActive     *bool              `json:"is_active,omitempty"`
	MaxAttempts  int                `json:"max_attempts,omitempty"`
}

type automationNotifyConfig struct {
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Recipient *Approver `json:"recipient,omitempty"`
}

type automationUpdateConfig struct {
	Field string `json:"field"`
	Value any    `json:"value"`
}

type automationTaskConfig struct {
	Title    string   `json:"title"`
	Assignee Approver `json:"assignee"`
	DueHours int      `json:"due_hours,omitempty"`
}

type automationAssignConfig struct {
	Field    string   `json:"field"`
	Assignee Approver `json:"assignee"`
}

type automationWebhookConfig struct {
	URL       string `json:"url"`
	SecretEnv string `json:"secret_env"`
}

type automationEventDescriptor struct {
	Event       string `json:"event"`
	Subject     string `json:"subject"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

var automationEventCatalog = []automationEventDescriptor{
	{Event: "opportunity.won", Subject: "opportunity", Label: "Opportunity won", Description: "An opportunity enters a stage whose outcome is Won."},
	{Event: "leave.approved", Subject: "leave_request", Label: "Leave approved", Description: "A legacy or centrally managed leave request becomes approved."},
	{Event: "claim.submitted", Subject: "expense_claim", Label: "Claim submitted", Description: "An expense claim enters Submitted through any approval path."},
}

var automationEnvironmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,100}$`)

func automationEvent(event string) (automationEventDescriptor, bool) {
	for _, descriptor := range automationEventCatalog {
		if descriptor.Event == event {
			return descriptor, true
		}
	}
	return automationEventDescriptor{}, false
}

func validateAutomationField(field string) error {
	if !workflowFieldName.MatchString(field) {
		return fmt.Errorf("invalid target field")
	}
	switch field {
	case "id", "org_id", "workspace_id", "status", "approval_status", "workflow_approval_status", "stage_id", "created_at", "updated_at":
		return fmt.Errorf("automation cannot update identity, scope, lifecycle or audit timestamp fields")
	}
	return nil
}

func validateAutomationWebhook(config automationWebhookConfig) error {
	parsed, err := url.Parse(config.URL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" || len(config.URL) > 2048 {
		return fmt.Errorf("webhook requires a valid HTTPS URL without credentials or fragments")
	}
	if !automationEnvironmentName.MatchString(config.SecretEnv) {
		return fmt.Errorf("secret_env must name a signing-secret environment variable, not contain a secret")
	}
	return nil
}

func validateAutomationAction(action automationAction) error {
	switch action.Action {
	case "notify":
		var config automationNotifyConfig
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		if strings.TrimSpace(config.Title) == "" || len(config.Title) > 200 || len(config.Body) > 4000 {
			return fmt.Errorf("notification title is required and content is too long")
		}
		if config.Recipient != nil {
			return validateApprover(*config.Recipient)
		}
	case "update_field":
		var config automationUpdateConfig
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		return validateAutomationField(config.Field)
	case "create_task":
		var config automationTaskConfig
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		if strings.TrimSpace(config.Title) == "" || len(config.Title) > 200 || config.DueHours < 0 || config.DueHours > 8760 {
			return fmt.Errorf("task title is required and due_hours must be between 0 and 8760")
		}
		return validateApprover(config.Assignee)
	case "assign_user":
		var config automationAssignConfig
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		if err := validateAutomationField(config.Field); err != nil {
			return err
		}
		return validateApprover(config.Assignee)
	case "webhook":
		var config automationWebhookConfig
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		return validateAutomationWebhook(config)
	default:
		return fmt.Errorf("unsupported automation action %q", action.Action)
	}
	return nil
}

func normalizeAutomationRule(input *automationRuleInput) error {
	input.Name = strings.TrimSpace(input.Name)
	input.TriggerEvent = strings.TrimSpace(strings.ToLower(input.TriggerEvent))
	if input.Name == "" || len(input.Name) > 200 {
		return services.BadRequest("a rule name of up to 200 characters is required")
	}
	if _, ok := automationEvent(input.TriggerEvent); !ok {
		return services.BadRequest("unsupported trigger event")
	}
	if err := validateCondition(input.Conditions); err != nil {
		return services.BadRequest("invalid automation conditions: " + err.Error())
	}
	if len(input.Actions) == 0 || len(input.Actions) > 20 {
		return services.BadRequest("an automation rule requires 1–20 actions")
	}
	for _, action := range input.Actions {
		if err := validateAutomationAction(action); err != nil {
			return services.BadRequest(fmt.Sprintf("%s action: %v", action.Action, err))
		}
	}
	if input.MaxAttempts == 0 {
		input.MaxAttempts = 5
	}
	if input.MaxAttempts < 1 || input.MaxAttempts > 10 {
		return services.BadRequest("max_attempts must be between 1 and 10")
	}
	if input.IsActive == nil {
		value := true
		input.IsActive = &value
	}
	return nil
}

func automationRuleJSON(id uuid.UUID, input automationRuleInput) map[string]any {
	return map[string]any{
		"id": id, "name": input.Name, "trigger_event": input.TriggerEvent,
		"conditions": input.Conditions, "actions": input.Actions,
		"is_active": *input.IsActive, "max_attempts": input.MaxAttempts,
	}
}

func (h *Handler) ListAutomationEvents(w http.ResponseWriter, r *http.Request) {
	services.JSON(w, http.StatusOK, map[string]any{"data": automationEventCatalog})
}

func (h *Handler) ListAutomationRules(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `SELECT r.id,r.name,r.trigger_event,r.conditions,r.actions,r.is_active,r.max_attempts,r.created_at,r.updated_at,
		(SELECT count(*) FROM automation_run_log l WHERE l.rule_id=r.id) AS run_count,
		last.status,last.last_run_at,last.last_error
		FROM automation_rule r
		LEFT JOIN LATERAL (SELECT l.status,l.last_run_at,l.last_error FROM automation_run_log l WHERE l.rule_id=r.id ORDER BY l.created_at DESC LIMIT 1) last ON TRUE
		WHERE r.org_id=$1 ORDER BY r.name`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id uuid.UUID
		var name, event string
		var conditions, actions json.RawMessage
		var active bool
		var attempts int
		var createdAt, updatedAt time.Time
		var runCount int
		var lastStatus, lastError *string
		var lastRun *time.Time
		if err := rows.Scan(&id, &name, &event, &conditions, &actions, &active, &attempts, &createdAt, &updatedAt, &runCount, &lastStatus, &lastRun, &lastError); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": id, "name": name, "trigger_event": event, "conditions": conditions, "actions": actions,
			"is_active": active, "max_attempts": attempts, "created_at": createdAt, "updated_at": updatedAt, "run_count": runCount,
			"last_status": lastStatus, "last_run_at": lastRun, "last_error": lastError})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *Handler) CreateAutomationRule(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var input automationRuleInput
	if err := services.Decode(r, &input); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := normalizeAutomationRule(&input); err != nil {
		services.Error(w, r, err)
		return
	}
	conditions, _ := json.Marshal(input.Conditions)
	actions, _ := json.Marshal(input.Actions)
	var id uuid.UUID
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		return q.QueryRow(r.Context(), `INSERT INTO automation_rule(workspace_id,org_id,name,trigger_event,conditions,actions,is_active,max_attempts,created_by)
			VALUES(client_workspace_id($1),$1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`,
			p.OrgID, input.Name, input.TriggerEvent, string(conditions), string(actions), *input.IsActive, input.MaxAttempts, p.UserID).Scan(&id)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	audit, _ := json.Marshal(map[string]any{"name": input.Name, "trigger_event": input.TriggerEvent, "is_active": *input.IsActive})
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "automation_rule", id, "create", "", string(audit))
	services.JSON(w, http.StatusCreated, map[string]any{"data": automationRuleJSON(id, input)})
}

func (h *Handler) PutAutomationRule(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid automation rule ID"))
		return
	}
	var input automationRuleInput
	if err := services.Decode(r, &input); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := normalizeAutomationRule(&input); err != nil {
		services.Error(w, r, err)
		return
	}
	conditions, _ := json.Marshal(input.Conditions)
	actions, _ := json.Marshal(input.Actions)
	var oldName, oldEvent string
	var oldActive bool
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		if err := q.QueryRow(r.Context(), `SELECT name,trigger_event,is_active FROM automation_rule WHERE id=$1 AND org_id=$2 FOR UPDATE`, id, p.OrgID).Scan(&oldName, &oldEvent, &oldActive); err != nil {
			return services.NotFound("automation rule not found")
		}
		_, err := q.Exec(r.Context(), `UPDATE automation_rule SET name=$3,trigger_event=$4,conditions=$5,actions=$6,is_active=$7,max_attempts=$8,updated_at=now() WHERE id=$1 AND org_id=$2`,
			id, p.OrgID, input.Name, input.TriggerEvent, string(conditions), string(actions), *input.IsActive, input.MaxAttempts)
		return err
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	oldAudit, _ := json.Marshal(map[string]any{"name": oldName, "trigger_event": oldEvent, "is_active": oldActive})
	newAudit, _ := json.Marshal(map[string]any{"name": input.Name, "trigger_event": input.TriggerEvent, "is_active": *input.IsActive})
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "automation_rule", id, "update", string(oldAudit), string(newAudit))
	services.JSON(w, http.StatusOK, map[string]any{"data": automationRuleJSON(id, input)})
}

func (h *Handler) PatchAutomationRule(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid automation rule ID"))
		return
	}
	var input struct {
		IsActive *bool `json:"is_active"`
	}
	if err := services.Decode(r, &input); err != nil || input.IsActive == nil {
		services.Error(w, r, services.BadRequest("is_active is required"))
		return
	}
	var oldActive bool
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		if err := q.QueryRow(r.Context(), `SELECT is_active FROM automation_rule WHERE id=$1 AND org_id=$2 FOR UPDATE`, id, p.OrgID).Scan(&oldActive); err != nil {
			return services.NotFound("automation rule not found")
		}
		_, err := q.Exec(r.Context(), `UPDATE automation_rule SET is_active=$3,updated_at=now() WHERE id=$1 AND org_id=$2`, id, p.OrgID, *input.IsActive)
		return err
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	oldAudit, _ := json.Marshal(map[string]any{"is_active": oldActive})
	audit, _ := json.Marshal(map[string]any{"is_active": *input.IsActive})
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "automation_rule", id, "status_change", string(oldAudit), string(audit))
	services.JSON(w, http.StatusOK, map[string]any{"id": id, "is_active": *input.IsActive})
}

func (h *Handler) ListAutomationRuns(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid automation rule ID"))
		return
	}
	var exists bool
	if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM automation_rule WHERE id=$1 AND org_id=$2)`, id, p.OrgID).Scan(&exists); err != nil || !exists {
		services.Error(w, r, services.NotFound("automation rule not found"))
		return
	}
	pg := services.ParsePage(r)
	rows, err := h.DB.Query(r.Context(), `SELECT id,event_id,event_name,subject,record_id,requester_id,status,attempt_count,max_attempts,next_run_at,last_run_at,completed_at,last_error,created_at
		FROM automation_run_log WHERE rule_id=$1 AND org_id=$2 ORDER BY created_at DESC LIMIT $3 OFFSET $4`, id, p.OrgID, pg.Limit, pg.Offset)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var runID, eventID, recordID uuid.UUID
		var requesterID *uuid.UUID
		var eventName, subject, status string
		var attempts, maxAttempts int
		var nextRun time.Time
		var lastRun, completed *time.Time
		var lastError *string
		var createdAt time.Time
		if err := rows.Scan(&runID, &eventID, &eventName, &subject, &recordID, &requesterID, &status, &attempts, &maxAttempts, &nextRun, &lastRun, &completed, &lastError, &createdAt); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": runID, "event_id": eventID, "event_name": eventName, "subject": subject, "record_id": recordID,
			"requester_id": requesterID, "status": status, "attempt_count": attempts, "max_attempts": maxAttempts, "next_run_at": nextRun,
			"last_run_at": lastRun, "completed_at": completed, "last_error": lastError, "created_at": createdAt})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out, "limit": pg.Limit, "offset": pg.Offset})
}
