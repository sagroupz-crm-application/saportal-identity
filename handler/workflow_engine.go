package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"identity/services"
)

type workflowSubject struct {
	WorkspaceID       uuid.UUID
	Subject           string
	Label             string
	SourceTable       *string
	RequesterField    *string
	ScopeField        string
	StatusField       *string
	StatusValues      map[string]string
	CustomFieldsField *string
}

type workflowDefinition struct {
	ID        uuid.UUID  `json:"id"`
	OrgID     uuid.UUID  `json:"org_id"`
	Subject   string     `json:"subject"`
	Name      string     `json:"name"`
	Version   int        `json:"version"`
	Status    string     `json:"status"`
	CreatedBy *uuid.UUID `json:"created_by,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

type workflowInstance struct {
	ID                uuid.UUID
	WorkspaceID       uuid.UUID
	OrgID             uuid.UUID
	Subject           string
	RecordID          uuid.UUID
	DefinitionID      uuid.UUID
	DefinitionVersion int
	RequesterID       uuid.UUID
	CurrentStepID     *uuid.UUID
	State             string
	Snapshot          map[string]any
	Attempt           int
}

var workflowIdentifier = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,62}$`)

func quoteWorkflowIdentifier(value string) (string, error) {
	if !workflowIdentifier.MatchString(value) {
		return "", fmt.Errorf("invalid workflow registry identifier")
	}
	return `"` + value + `"`, nil
}

func (h *Handler) workflowSubject(ctx context.Context, q services.Querier, workspaceID uuid.UUID, subject string) (workflowSubject, error) {
	var result workflowSubject
	var source, requester, status, custom *string
	var values json.RawMessage
	err := q.QueryRow(ctx, `SELECT workspace_id,subject,label,source_table,requester_field,scope_field,status_field,status_values,custom_fields_field
		FROM workflow_subjects WHERE workspace_id=$1 AND subject=$2 AND is_active`, workspaceID, subject).
		Scan(&result.WorkspaceID, &result.Subject, &result.Label, &source, &requester, &result.ScopeField, &status, &values, &custom)
	if err != nil {
		return result, services.BadRequest("unsupported or inactive workflow subject")
	}
	result.SourceTable, result.RequesterField, result.StatusField, result.CustomFieldsField = source, requester, status, custom
	if err := json.Unmarshal(values, &result.StatusValues); err != nil {
		return result, fmt.Errorf("invalid subject status registry: %w", err)
	}
	return result, nil
}

func (h *Handler) workspaceForOrg(ctx context.Context, q services.Querier, orgID uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	if err := q.QueryRow(ctx, `SELECT client_workspace_id($1)`, orgID).Scan(&id); err != nil {
		return id, err
	}
	return id, nil
}

func loadWorkflowRecord(ctx context.Context, q services.Querier, subject workflowSubject, recordID uuid.UUID) (map[string]any, error) {
	if subject.SourceTable == nil {
		return nil, services.BadRequest("this subject requires a record snapshot")
	}
	table, err := quoteWorkflowIdentifier(*subject.SourceTable)
	if err != nil {
		return nil, err
	}
	scope, err := quoteWorkflowIdentifier(subject.ScopeField)
	if err != nil {
		return nil, err
	}
	condition := fmt.Sprintf("client_workspace_id(t.%s)=$2", scope)
	if subject.ScopeField == "workspace_id" {
		condition = fmt.Sprintf("t.%s=$2", scope)
	}
	var raw json.RawMessage
	if err := q.QueryRow(ctx, fmt.Sprintf(`SELECT to_jsonb(t) FROM %s t WHERE t.id=$1 AND %s`, table, condition), recordID, subject.WorkspaceID).Scan(&raw); err != nil {
		if err == pgx.ErrNoRows {
			return nil, services.NotFound("workflow subject record not found in this workspace")
		}
		return nil, err
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, err
	}
	return record, nil
}

func requesterFromRecord(subject workflowSubject, record map[string]any, fallback uuid.UUID) uuid.UUID {
	if subject.RequesterField != nil {
		if value, ok := record[*subject.RequesterField].(string); ok {
			if id, err := uuid.Parse(value); err == nil {
				return id
			}
		}
	}
	if subject.Subject == "opportunity" {
		if value, ok := record["created_by"].(string); ok {
			if id, err := uuid.Parse(value); err == nil {
				return id
			}
		}
	}
	return fallback
}

func loadWorkflowDefinition(ctx context.Context, q services.Querier, orgID uuid.UUID, id uuid.UUID) (workflowDefinition, error) {
	var definition workflowDefinition
	err := q.QueryRow(ctx, `SELECT id,org_id,subject,name,version,status,created_by,created_at FROM workflow_definition WHERE id=$1 AND org_id=$2`, id, orgID).
		Scan(&definition.ID, &definition.OrgID, &definition.Subject, &definition.Name, &definition.Version, &definition.Status, &definition.CreatedBy, &definition.CreatedAt)
	return definition, err
}

func loadWorkflowSteps(ctx context.Context, q services.Querier, definitionID uuid.UUID) ([]workflowStep, error) {
	rows, err := q.Query(ctx, `SELECT id,definition_id,step_order,type,label,config,is_active FROM workflow_step WHERE definition_id=$1 ORDER BY step_order,id`, definitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	steps := []workflowStep{}
	for rows.Next() {
		var step workflowStep
		if err := rows.Scan(&step.ID, &step.DefinitionID, &step.StepOrder, &step.Type, &step.Label, &step.Config, &step.IsActive); err != nil {
			return nil, err
		}
		steps = append(steps, step)
	}
	return steps, rows.Err()
}

func loadWorkflowInstance(ctx context.Context, q services.Querier, orgID, id uuid.UUID, lock bool) (workflowInstance, error) {
	var instance workflowInstance
	var raw json.RawMessage
	query := `SELECT id,workspace_id,org_id,subject,record_id,definition_id,definition_version,requester_id,current_step_id,state,record_snapshot,attempt
		FROM workflow_instance WHERE id=$1 AND org_id=$2`
	if lock {
		query += ` FOR UPDATE`
	}
	err := q.QueryRow(ctx, query, id, orgID).Scan(&instance.ID, &instance.WorkspaceID, &instance.OrgID, &instance.Subject,
		&instance.RecordID, &instance.DefinitionID, &instance.DefinitionVersion, &instance.RequesterID, &instance.CurrentStepID,
		&instance.State, &raw, &instance.Attempt)
	if err == nil {
		if err := json.Unmarshal(raw, &instance.Snapshot); err != nil {
			return instance, err
		}
	}
	return instance, err
}

func workflowEvent(ctx context.Context, q services.Querier, instance workflowInstance, eventType string, actorID uuid.UUID, payload map[string]any) error {
	if payload == nil {
		payload = map[string]any{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `INSERT INTO workflow_event(workspace_id,org_id,instance_id,event_type,actor_id,payload) VALUES($1,$2,$3,$4,NULLIF($5,'00000000-0000-0000-0000-000000000000')::uuid,$6)`,
		instance.WorkspaceID, instance.OrgID, instance.ID, eventType, actorID, string(raw)); err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO audit_logs(org_id,entity,entity_id,action,actor_id,new_val,ip_address) VALUES($1,'workflow_instance',$2,$3,NULLIF($4,'00000000-0000-0000-0000-000000000000')::uuid,$5,NULLIF($6,'')::inet)`,
		instance.OrgID, instance.ID, "workflow."+eventType, actorID, services.RedactAuditJSON(string(raw)), services.ClientIPFromContext(ctx))
	return err
}

func workflowNotify(ctx context.Context, q services.Querier, orgID, userID, instanceID uuid.UUID, title, body string) error {
	if userID == uuid.Nil {
		return nil
	}
	_, err := q.Exec(ctx, `INSERT INTO notifications(org_id,user_id,kind,title,body,link) VALUES($1,$2,'approval',$3,$4,$5)`,
		orgID, userID, title, body, "/workflows?instance="+instanceID.String())
	return err
}

func resolveFieldUser(record map[string]any, field string) (uuid.UUID, error) {
	value := conditionField(record, field)
	text, ok := value.(string)
	if !ok {
		return uuid.Nil, fmt.Errorf("field %s does not contain a user UUID", field)
	}
	id, err := uuid.Parse(text)
	if err != nil {
		return uuid.Nil, fmt.Errorf("field %s does not contain a user UUID", field)
	}
	return id, nil
}

func resolveApprovers(ctx context.Context, q services.Querier, workspaceID, requesterID uuid.UUID, record map[string]any, approver Approver) ([]uuid.UUID, error) {
	if err := validateApprover(approver); err != nil {
		return nil, err
	}
	ids := []uuid.UUID{}
	addRowIDs := func(rows services.Rows, err error) ([]uuid.UUID, error) {
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			ids = append(ids, id)
		}
		return ids, rows.Err()
	}
	switch approver.Type {
	case "role":
		return addRowIDs(q.Query(ctx, `SELECT DISTINCT u.id FROM users u LEFT JOIN roles r ON r.id=u.role_id
			WHERE u.workspace_id=$1 AND u.is_active AND (u.role::text=$2 OR r.name=$2 OR r.id::text=$2) ORDER BY u.id`, workspaceID, approver.Ref))
	case "person":
		id, _ := uuid.Parse(approver.Ref)
		return addRowIDs(q.Query(ctx, `SELECT id FROM users WHERE id=$1 AND workspace_id=$2 AND is_active`, id, workspaceID))
	case "reporting_manager":
		return addRowIDs(q.Query(ctx, `SELECT m.id FROM users u JOIN users m ON m.id=u.manager_id AND m.is_active WHERE u.id=$1 AND u.workspace_id=$2`, requesterID, workspaceID))
	case "org_unit_manager":
		if approver.Ref != "" {
			unitID, _ := uuid.Parse(approver.Ref)
			return addRowIDs(q.Query(ctx, `SELECT m.id FROM organization_units ou JOIN users m ON m.id=ou.manager_id AND m.is_active
				WHERE ou.id=$1 AND ou.workspace_id=$2 AND ou.is_active`, unitID, workspaceID))
		}
		return addRowIDs(q.Query(ctx, `SELECT DISTINCT m.id FROM user_unit_memberships um JOIN organization_units ou ON ou.id=um.unit_id
			JOIN users m ON m.id=ou.manager_id AND m.is_active WHERE um.user_id=$1 AND um.workspace_id=$2 AND ou.is_active
			  AND (um.valid_from IS NULL OR um.valid_from<=CURRENT_DATE) AND (um.valid_to IS NULL OR um.valid_to>=CURRENT_DATE)
			ORDER BY m.id`, requesterID, workspaceID))
	case "hierarchy_level":
		return addRowIDs(q.Query(ctx, `SELECT DISTINCT u.id FROM user_unit_memberships um JOIN hierarchy_levels hl ON hl.id=um.level_id
			JOIN users u ON u.id=um.user_id AND u.is_active WHERE um.workspace_id=$1 AND hl.code=$2
			  AND (um.valid_from IS NULL OR um.valid_from<=CURRENT_DATE) AND (um.valid_to IS NULL OR um.valid_to>=CURRENT_DATE) ORDER BY u.id`, workspaceID, approver.Ref))
	case "field_user":
		id, err := resolveFieldUser(record, approver.Ref)
		if err != nil {
			return nil, err
		}
		return addRowIDs(q.Query(ctx, `SELECT id FROM users WHERE id=$1 AND workspace_id=$2 AND is_active`, id, workspaceID))
	}
	return nil, fmt.Errorf("unsupported approver")
}

func activeDelegate(ctx context.Context, q services.Querier, workspaceID, delegator uuid.UUID, subject string, today time.Time) (uuid.UUID, error) {
	var id uuid.UUID
	err := q.QueryRow(ctx, `SELECT delegate_id FROM approval_delegation
		WHERE workspace_id=$1 AND delegator_id=$2 AND is_active AND from_date<=$3 AND to_date>=$3
		  AND (cardinality(subjects)=0 OR $4=ANY(subjects)) ORDER BY created_at DESC LIMIT 1`, workspaceID, delegator, today, subject).Scan(&id)
	if err == pgx.ErrNoRows {
		return uuid.Nil, nil
	}
	return id, err
}

func delegationApplies(from, to time.Time, subjects []string, subject string, active bool, today time.Time) bool {
	if !active || today.Before(from) || today.After(to) {
		return false
	}
	if len(subjects) == 0 {
		return true
	}
	for _, value := range subjects {
		if value == subject {
			return true
		}
	}
	return false
}

func alreadyApproved(ctx context.Context, q services.Querier, instance workflowInstance, userID uuid.UUID) (bool, error) {
	var approved bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workflow_task WHERE instance_id=$1 AND status='approved' AND (assignee_id=$2 OR delegated_from=$2))`, instance.ID, userID).Scan(&approved)
	return approved, err
}

func (h *Handler) resolvedWithFallback(ctx context.Context, q services.Querier, instance workflowInstance, config ApprovalStepConfig) ([]uuid.UUID, error) {
	ids, err := resolveApprovers(ctx, q, instance.WorkspaceID, instance.RequesterID, instance.Snapshot, config.Approver)
	if err == nil && len(ids) > 0 {
		return ids, nil
	}
	if config.Fallback == nil {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("no active approver could be resolved")
	}
	if eventErr := workflowEvent(ctx, q, instance, "approver.fallback", uuid.Nil, map[string]any{"from_type": config.Approver.Type, "fallback_type": config.Fallback.Type}); eventErr != nil {
		return nil, eventErr
	}
	ids, fallbackErr := resolveApprovers(ctx, q, instance.WorkspaceID, instance.RequesterID, instance.Snapshot, *config.Fallback)
	if fallbackErr != nil {
		return nil, fallbackErr
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no active fallback approver could be resolved")
	}
	return ids, nil
}

func uniqueWorkflowUsers(ids []uuid.UUID) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id != uuid.Nil && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

func (h *Handler) createApprovalTasks(ctx context.Context, q services.Querier, instance workflowInstance, step workflowStep, branchKey, branchMode, branchLabel string, config ApprovalStepConfig, actorID uuid.UUID) (int, error) {
	matched, err := EvaluateCondition(config.Condition, instance.Snapshot)
	if err != nil {
		return 0, err
	}
	if !matched {
		return 0, workflowEvent(ctx, q, instance, "step.skipped", actorID, map[string]any{"step_id": step.ID, "branch": branchKey, "reason": "condition_false"})
	}
	ids, err := h.resolvedWithFallback(ctx, q, instance, config)
	if err != nil {
		return 0, err
	}
	ids = uniqueWorkflowUsers(ids)
	today := h.now()
	created := 0
	for _, approverID := range ids {
		if approverID == instance.RequesterID && !config.AllowSelfApprove {
			if config.SkipIfRequesterIsApprover {
				if err := workflowEvent(ctx, q, instance, "approver.skipped", actorID, map[string]any{"step_id": step.ID, "user_id": approverID, "reason": "requester"}); err != nil {
					return created, err
				}
				continue
			}
			return created, fmt.Errorf("requester cannot approve their own request")
		}
		if config.SkipIfAlreadyApproved {
			approved, err := alreadyApproved(ctx, q, instance, approverID)
			if err != nil {
				return created, err
			}
			if approved {
				if err := workflowEvent(ctx, q, instance, "approver.skipped", actorID, map[string]any{"step_id": step.ID, "user_id": approverID, "reason": "already_approved"}); err != nil {
					return created, err
				}
				continue
			}
		}
		assignee, delegatedFrom := approverID, uuid.Nil
		delegate, err := activeDelegate(ctx, q, instance.WorkspaceID, approverID, instance.Subject, today)
		if err != nil {
			return created, err
		}
		if delegate != uuid.Nil {
			if delegate == instance.RequesterID && !config.AllowSelfApprove {
				return created, fmt.Errorf("delegation would route approval to the requester")
			}
			assignee, delegatedFrom = delegate, approverID
		}
		var due *time.Time
		if config.SLAHours > 0 {
			value := today.Add(time.Duration(config.SLAHours) * time.Hour)
			due = &value
		}
		if _, err := q.Exec(ctx, `INSERT INTO workflow_task(workspace_id,org_id,instance_id,step_id,assignee_id,delegated_from,branch_key,branch_mode,due_at,attempt)
			VALUES($1,$2,$3,$4,$5,NULLIF($6,'00000000-0000-0000-0000-000000000000')::uuid,$7,$8,$9,$10)`, instance.WorkspaceID, instance.OrgID,
			instance.ID, step.ID, assignee, delegatedFrom, branchKey, branchMode, due, instance.Attempt); err != nil {
			return created, err
		}
		created++
		if delegatedFrom != uuid.Nil {
			if err := workflowEvent(ctx, q, instance, "task.delegated", actorID, map[string]any{"step_id": step.ID, "from": delegatedFrom, "to": assignee}); err != nil {
				return created, err
			}
		}
		label := step.Label
		if branchLabel != "" {
			label += " — " + branchLabel
		}
		if err := workflowNotify(ctx, q, instance.OrgID, assignee, instance.ID, "Approval required: "+label, fmt.Sprintf("%s request %s is waiting for your decision.", instance.Subject, instance.RecordID)); err != nil {
			return created, err
		}
	}
	return created, nil
}

func (h *Handler) updateSubjectState(ctx context.Context, q services.Querier, instance workflowInstance, state string) error {
	if instance.Subject == "timesheet_week" {
		entryState := state
		if state == "withdrawn" || state == "sent_back" {
			entryState = "rejected"
		}
		if _, err := q.Exec(ctx, `UPDATE timesheets SET status=$3::entry_status,updated_at=now(),
			approved_at=CASE WHEN $3='approved' THEN now() ELSE approved_at END
			WHERE submission_id=$1 AND org_id=$2`, instance.RecordID, instance.OrgID, entryState); err != nil {
			return err
		}
	}
	subject, err := h.workflowSubject(ctx, q, instance.WorkspaceID, instance.Subject)
	if err != nil {
		return err
	}
	value := subject.StatusValues[state]
	if subject.StatusField == nil || value == "" || subject.SourceTable == nil {
		return nil
	}
	table, _ := quoteWorkflowIdentifier(*subject.SourceTable)
	field, _ := quoteWorkflowIdentifier(*subject.StatusField)
	scope, _ := quoteWorkflowIdentifier(subject.ScopeField)
	var dataType, udtName string
	if err := q.QueryRow(ctx, `SELECT data_type,udt_name FROM information_schema.columns WHERE table_schema='public' AND table_name=$1 AND column_name=$2`, *subject.SourceTable, *subject.StatusField).Scan(&dataType, &udtName); err != nil {
		return err
	}
	assignment := fmt.Sprintf("%s=$2", field)
	if dataType == "USER-DEFINED" {
		cast, _ := quoteWorkflowIdentifier(udtName)
		assignment = fmt.Sprintf("%s=$2::%s", field, cast)
	}
	var hasUpdatedAt bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='public' AND table_name=$1 AND column_name='updated_at')`, *subject.SourceTable).Scan(&hasUpdatedAt); err != nil {
		return err
	}
	if hasUpdatedAt {
		assignment += ",updated_at=now()"
	}
	scopeCondition := fmt.Sprintf("client_workspace_id(%s)=$3", scope)
	if subject.ScopeField == "workspace_id" {
		scopeCondition = fmt.Sprintf("%s=$3", scope)
	}
	_, err = q.Exec(ctx, fmt.Sprintf("UPDATE %s SET %s WHERE id=$1 AND %s", table, assignment, scopeCondition), instance.RecordID, value, instance.WorkspaceID)
	return err
}

func (h *Handler) finishWorkflow(ctx context.Context, q services.Querier, instance workflowInstance, state string, actorID uuid.UUID, comment string) error {
	if _, err := q.Exec(ctx, `UPDATE workflow_instance SET state=$3,current_step_id=NULL,completed_at=now(),updated_at=now() WHERE id=$1 AND org_id=$2`, instance.ID, instance.OrgID, state); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `UPDATE workflow_task SET status='skipped',decided_at=now(),comment=COALESCE(comment,$3) WHERE instance_id=$1 AND status='open' AND $2 IN ('approved','rejected','withdrawn')`, instance.ID, state, comment); err != nil {
		return err
	}
	if err := h.updateSubjectState(ctx, q, instance, state); err != nil {
		return err
	}
	if err := workflowEvent(ctx, q, instance, "instance."+state, actorID, map[string]any{"comment": comment}); err != nil {
		return err
	}
	return workflowNotify(ctx, q, instance.OrgID, instance.RequesterID, instance.ID, "Workflow "+strings.ReplaceAll(state, "_", " "), "Your "+instance.Subject+" workflow is now "+state+".")
}

func nextWorkflowStep(steps []workflowStep, current *uuid.UUID) *workflowStep {
	for i := range steps {
		if current == nil {
			return &steps[0]
		}
		if current != nil && steps[i].ID == *current {
			for j := i + 1; j < len(steps); j++ {
				return &steps[j]
			}
			return nil
		}
	}
	return nil
}

func stepByID(steps []workflowStep, id string) *workflowStep {
	for i := range steps {
		if steps[i].ID.String() == id {
			return &steps[i]
		}
	}
	return nil
}

// advanceWorkflow runs inside the caller's OrgTx. Every transition locks the
// instance and uses its pinned definition, so later versions cannot affect it.
func (h *Handler) advanceWorkflow(ctx context.Context, q services.Querier, instance workflowInstance, actorID uuid.UUID, resume bool) error {
	// A resubmission reopens the native module record as well as the central
	// instance; condition-only definitions may immediately finish afterward.
	if err := h.updateSubjectState(ctx, q, instance, "pending"); err != nil {
		return err
	}
	steps, err := loadWorkflowSteps(ctx, q, instance.DefinitionID)
	if err != nil {
		return err
	}
	current := instance.CurrentStepID
	for transitions := 0; transitions < 100; transitions++ {
		var step *workflowStep
		if resume && current != nil {
			step = stepByID(steps, current.String())
			resume = false
		} else {
			step = nextWorkflowStep(steps, current)
		}
		if step == nil {
			return h.finishWorkflow(ctx, q, instance, "approved", actorID, "")
		}
		current = &step.ID
		if _, err := q.Exec(ctx, `UPDATE workflow_instance SET current_step_id=$3,state='pending',updated_at=now() WHERE id=$1 AND org_id=$2`, instance.ID, instance.OrgID, step.ID); err != nil {
			return err
		}
		instance.CurrentStepID = &step.ID
		instance.State = "pending"
		if !step.IsActive {
			if err := workflowEvent(ctx, q, instance, "step.skipped", actorID, map[string]any{"step_id": step.ID, "reason": "inactive"}); err != nil {
				return err
			}
			continue
		}
		switch step.Type {
		case "approval":
			var config ApprovalStepConfig
			if err := decodeWorkflowJSON(step.Config, &config); err != nil {
				return err
			}
			created, err := h.createApprovalTasks(ctx, q, instance, *step, "", "any_one", "", config, actorID)
			if err != nil {
				return err
			}
			if created == 0 {
				continue
			}
			return workflowEvent(ctx, q, instance, "step.started", actorID, map[string]any{"step_id": step.ID, "label": step.Label, "tasks": created})
		case "parallel":
			var config ParallelStepConfig
			if err := decodeWorkflowJSON(step.Config, &config); err != nil {
				return err
			}
			created := 0
			for _, branch := range config.Steps {
				count, err := h.createApprovalTasks(ctx, q, instance, *step, branch.Key, branch.Mode, branch.Label, branch.ApprovalStepConfig, actorID)
				if err != nil {
					return err
				}
				created += count
			}
			if created == 0 {
				continue
			}
			return workflowEvent(ctx, q, instance, "step.started", actorID, map[string]any{"step_id": step.ID, "label": step.Label, "mode": config.Mode, "tasks": created})
		case "condition":
			var config ConditionStepConfig
			if err := decodeWorkflowJSON(step.Config, &config); err != nil {
				return err
			}
			matched, err := EvaluateCondition(config.Condition, instance.Snapshot)
			if err != nil {
				return err
			}
			target := config.IfFalse
			if matched {
				target = config.IfTrue
			}
			if err := workflowEvent(ctx, q, instance, "condition.evaluated", actorID, map[string]any{"step_id": step.ID, "matched": matched, "target": target}); err != nil {
				return err
			}
			if target == "end" {
				return h.finishWorkflow(ctx, q, instance, "approved", actorID, "")
			}
			next := stepByID(steps, target)
			if next == nil {
				return fmt.Errorf("condition target no longer exists in pinned definition")
			}
			current = &next.ID
			// Process the target directly rather than its successor.
			resume = true
		case "action":
			var config ActionStepConfig
			if err := decodeWorkflowJSON(step.Config, &config); err != nil {
				return err
			}
			if err := h.executeWorkflowAction(ctx, q, instance, *step, config, actorID); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("workflow exceeded the 100-transition safety limit")
}

func (h *Handler) executeWorkflowAction(ctx context.Context, q services.Querier, instance workflowInstance, step workflowStep, action ActionStepConfig, actorID uuid.UUID) error {
	switch action.Action {
	case "notify":
		var config struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		}
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		if err := workflowNotify(ctx, q, instance.OrgID, instance.RequesterID, instance.ID, config.Title, config.Body); err != nil {
			return err
		}
	case "update_field":
		var config struct {
			Field string `json:"field"`
			Value any    `json:"value"`
		}
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		if err := h.executeWorkflowUpdate(ctx, q, instance, config.Field, config.Value); err != nil {
			return err
		}
		instance.Snapshot[config.Field] = config.Value
	case "create_task":
		var config struct {
			Title    string   `json:"title"`
			Assignee Approver `json:"assignee"`
			DueHours int      `json:"due_hours,omitempty"`
		}
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		ids, err := resolveApprovers(ctx, q, instance.WorkspaceID, instance.RequesterID, instance.Snapshot, config.Assignee)
		if err != nil {
			return err
		}
		for _, id := range uniqueWorkflowUsers(ids) {
			if err := workflowNotify(ctx, q, instance.OrgID, id, instance.ID, config.Title, "Workflow action task"); err != nil {
				return err
			}
		}
	case "webhook":
		if err := h.executeWorkflowWebhook(ctx, q, instance, action.Config); err != nil {
			return err
		}
	}
	return workflowEvent(ctx, q, instance, "action.completed", actorID, map[string]any{"step_id": step.ID, "action": action.Action})
}

func (h *Handler) executeWorkflowUpdate(ctx context.Context, q services.Querier, instance workflowInstance, field string, value any) error {
	subject, err := h.workflowSubject(ctx, q, instance.WorkspaceID, instance.Subject)
	if err != nil || subject.SourceTable == nil {
		return fmt.Errorf("workflow subject does not support field updates")
	}
	table, _ := quoteWorkflowIdentifier(*subject.SourceTable)
	scope, _ := quoteWorkflowIdentifier(subject.ScopeField)
	scopeCondition := fmt.Sprintf("client_workspace_id(%s)=$4", scope)
	if subject.ScopeField == "workspace_id" {
		scopeCondition = fmt.Sprintf("%s=$4", scope)
	}
	raw, _ := json.Marshal(value)
	if strings.HasPrefix(field, "cf.") {
		if subject.CustomFieldsField == nil {
			return fmt.Errorf("subject does not support custom fields")
		}
		custom, _ := quoteWorkflowIdentifier(*subject.CustomFieldsField)
		name := strings.TrimPrefix(field, "cf.")
		_, err = q.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s=jsonb_set(COALESCE(%s,'{}'::jsonb),ARRAY[$2],$3::jsonb,true) WHERE id=$1 AND %s`, table, custom, custom, scopeCondition), instance.RecordID, name, string(raw), instance.WorkspaceID)
		return err
	}
	if _, exists := instance.Snapshot[field]; !exists {
		return fmt.Errorf("update field does not exist on the subject record")
	}
	column, _ := quoteWorkflowIdentifier(field)
	var dataType string
	if err := q.QueryRow(ctx, `SELECT data_type FROM information_schema.columns WHERE table_schema='public' AND table_name=$1 AND column_name=$2`, *subject.SourceTable, field).Scan(&dataType); err != nil {
		return err
	}
	assignment := fmt.Sprintf("%s=$3::jsonb", column)
	if dataType != "jsonb" && dataType != "json" {
		assignment = fmt.Sprintf("%s=($3::jsonb#>>'{}')", column)
	}
	_, err = q.Exec(ctx, fmt.Sprintf("UPDATE %s SET %s WHERE id=$1 AND %s", table, assignment, scopeCondition), instance.RecordID, field, string(raw), instance.WorkspaceID)
	return err
}

func (h *Handler) executeWorkflowWebhook(ctx context.Context, q services.Querier, instance workflowInstance, raw json.RawMessage) error {
	var config struct {
		URL       string `json:"url"`
		SecretEnv string `json:"secret_env,omitempty"`
	}
	if err := decodeWorkflowJSON(raw, &config); err != nil {
		return err
	}
	parsed, err := url.Parse(config.URL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		return fmt.Errorf("invalid HTTPS webhook URL")
	}
	var settings json.RawMessage
	if err := q.QueryRow(ctx, `SELECT settings FROM client_workspaces WHERE id=$1`, instance.WorkspaceID).Scan(&settings); err != nil {
		return err
	}
	var values map[string]any
	_ = json.Unmarshal(settings, &values)
	allowed := false
	if list, ok := values["webhook_allowlist"].([]any); ok {
		for _, item := range list {
			if strings.EqualFold(fmt.Sprint(item), parsed.Hostname()) {
				allowed = true
			}
		}
	}
	if !allowed {
		return fmt.Errorf("webhook host is not in the workspace allowlist")
	}
	body, _ := json.Marshal(map[string]any{"instance_id": instance.ID, "subject": instance.Subject, "record_id": instance.RecordID, "state": instance.State})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, config.URL, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if config.SecretEnv != "" {
		secret := os.Getenv(config.SecretEnv)
		if secret == "" {
			return fmt.Errorf("webhook signing environment variable is not configured")
		}
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(body)
		req.Header.Set("X-SA-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	client := &http.Client{Timeout: 5 * time.Second}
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
