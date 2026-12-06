package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Condition is deliberately a small data language. It is never evaluated as
// code and accepts only the fields and operators below.
type Condition struct {
	All   []Condition `json:"all,omitempty"`
	Any   []Condition `json:"any,omitempty"`
	Field string      `json:"field,omitempty"`
	Op    string      `json:"op,omitempty"`
	Value any         `json:"value,omitempty"`
}

type Approver struct {
	Type string `json:"type"`
	Ref  string `json:"ref,omitempty"`
}

type ApprovalStepConfig struct {
	Approver                  Approver  `json:"approver"`
	Mode                      string    `json:"mode"`
	Condition                 Condition `json:"condition,omitempty"`
	SLAHours                  int       `json:"sla_hours,omitempty"`
	OnSLABreach               string    `json:"on_sla_breach,omitempty"`
	EscalateTo                *Approver `json:"escalate_to,omitempty"`
	Fallback                  *Approver `json:"fallback,omitempty"`
	AllowSendBack             bool      `json:"allow_send_back,omitempty"`
	SkipIfRequesterIsApprover bool      `json:"skip_if_requester_is_approver,omitempty"`
	SkipIfAlreadyApproved     bool      `json:"skip_if_already_approved,omitempty"`
	AllowSelfApprove          bool      `json:"allow_self_approve,omitempty"`
}

type ConditionStepConfig struct {
	Condition Condition `json:"condition"`
	IfTrue    string    `json:"if_true"`
	IfFalse   string    `json:"if_false"`
}

type ParallelBranch struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	ApprovalStepConfig
}

type ParallelStepConfig struct {
	Mode  string           `json:"mode"`
	Steps []ParallelBranch `json:"steps"`
}

type ActionStepConfig struct {
	Action string          `json:"action"`
	Config json.RawMessage `json:"config"`
}

type workflowStepInput struct {
	ID        string          `json:"id,omitempty"`
	StepOrder int             `json:"step_order"`
	Type      string          `json:"type"`
	Label     string          `json:"label"`
	Config    json.RawMessage `json:"config"`
	IsActive  bool            `json:"is_active"`
}

type workflowStep struct {
	ID           uuid.UUID       `json:"id"`
	DefinitionID uuid.UUID       `json:"definition_id"`
	StepOrder    int             `json:"step_order"`
	Type         string          `json:"type"`
	Label        string          `json:"label"`
	Config       json.RawMessage `json:"config"`
	IsActive     bool            `json:"is_active"`
}

var workflowFieldName = regexp.MustCompile(`^(?:cf\.)?[a-zA-Z][a-zA-Z0-9_]{0,127}$`)

func decodeWorkflowJSON(raw []byte, target any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return fmt.Errorf("invalid workflow configuration: %w", err)
	}
	if dec.More() {
		return fmt.Errorf("invalid workflow configuration: multiple JSON values")
	}
	return nil
}

func validateApprover(a Approver) error {
	if a.Ref != "" && strings.TrimSpace(a.Ref) != a.Ref {
		return fmt.Errorf("approver reference cannot start or end with whitespace")
	}
	switch a.Type {
	case "role":
		if strings.TrimSpace(a.Ref) == "" || len(a.Ref) > 150 {
			return fmt.Errorf("role approver requires a valid role reference")
		}
	case "person", "org_unit_manager":
		if a.Ref != "" {
			if _, err := uuid.Parse(a.Ref); err != nil {
				return fmt.Errorf("%s reference must be a UUID", a.Type)
			}
		}
		if a.Type == "person" && a.Ref == "" {
			return fmt.Errorf("person approver requires a user UUID")
		}
	case "reporting_manager":
		if a.Ref != "" {
			return fmt.Errorf("reporting_manager does not accept a reference")
		}
	case "hierarchy_level":
		if !workflowFieldName.MatchString(a.Ref) || strings.HasPrefix(a.Ref, "cf.") {
			return fmt.Errorf("hierarchy_level requires a level code")
		}
	case "field_user":
		if !workflowFieldName.MatchString(a.Ref) {
			return fmt.Errorf("field_user requires a record or cf.<name> field")
		}
	default:
		return fmt.Errorf("unsupported approver type %q", a.Type)
	}
	return nil
}

func validateCondition(c Condition) error {
	groups := 0
	if len(c.All) > 0 {
		groups++
	}
	if len(c.Any) > 0 {
		groups++
	}
	leaf := c.Field != "" || c.Op != "" || c.Value != nil
	if groups > 0 {
		if leaf || (len(c.All) > 0 && len(c.Any) > 0) {
			return fmt.Errorf("condition group cannot mix all, any and leaf expressions")
		}
		for _, child := range append(append([]Condition{}, c.All...), c.Any...) {
			if err := validateCondition(child); err != nil {
				return err
			}
		}
		return nil
	}
	if !leaf {
		return nil // an empty condition always matches
	}
	if !workflowFieldName.MatchString(c.Field) {
		return fmt.Errorf("invalid condition field %q", c.Field)
	}
	switch c.Op {
	case "=", "==", "eq", "!=", ">", ">=", "<", "<=", "contains", "in", "not_in":
		if c.Value == nil {
			return fmt.Errorf("operator %s requires a value", c.Op)
		}
	case "is_empty":
	default:
		return fmt.Errorf("unsupported condition operator %q", c.Op)
	}
	if (c.Op == "in" || c.Op == "not_in") && reflect.ValueOf(c.Value).Kind() != reflect.Slice {
		return fmt.Errorf("operator %s requires an array", c.Op)
	}
	return nil
}

func validateApprovalConfig(config ApprovalStepConfig) error {
	if err := validateApprover(config.Approver); err != nil {
		return err
	}
	if config.Mode == "" {
		config.Mode = "any_one"
	}
	if config.Mode != "any_one" && config.Mode != "all" {
		return fmt.Errorf("approval mode must be any_one or all")
	}
	if err := validateCondition(config.Condition); err != nil {
		return err
	}
	if config.SLAHours < 0 || config.SLAHours > 8760 {
		return fmt.Errorf("sla_hours must be between 0 and 8760")
	}
	switch config.OnSLABreach {
	case "", "remind", "escalate", "auto_approve", "auto_reject":
	default:
		return fmt.Errorf("invalid on_sla_breach action")
	}
	if config.OnSLABreach == "escalate" {
		if config.EscalateTo == nil {
			return fmt.Errorf("escalate requires escalate_to")
		} else if err := validateApprover(*config.EscalateTo); err != nil {
			return err
		}
	}
	if config.Fallback != nil {
		if err := validateApprover(*config.Fallback); err != nil {
			return err
		}
	}
	return nil
}

func validateWorkflowStep(step workflowStepInput, stepIDs map[string]bool) error {
	if step.StepOrder < 1 || step.StepOrder > 10000 {
		return fmt.Errorf("step_order must be between 1 and 10000")
	}
	if strings.TrimSpace(step.Label) == "" || len(step.Label) > 200 {
		return fmt.Errorf("step label is required and must not exceed 200 characters")
	}
	if step.ID != "" {
		if _, err := uuid.Parse(step.ID); err != nil {
			return fmt.Errorf("step id must be a UUID")
		}
	}
	switch step.Type {
	case "approval":
		var config ApprovalStepConfig
		if err := decodeWorkflowJSON(step.Config, &config); err != nil {
			return err
		}
		return validateApprovalConfig(config)
	case "condition":
		var config ConditionStepConfig
		if err := decodeWorkflowJSON(step.Config, &config); err != nil {
			return err
		}
		if err := validateCondition(config.Condition); err != nil {
			return err
		}
		if config.IfTrue == "" || config.IfFalse == "" {
			return fmt.Errorf("condition branches require if_true and if_false")
		}
		for _, target := range []string{config.IfTrue, config.IfFalse} {
			if target != "end" && !stepIDs[target] {
				return fmt.Errorf("condition target %q is not a step in this definition", target)
			}
		}
	case "parallel":
		var config ParallelStepConfig
		if err := decodeWorkflowJSON(step.Config, &config); err != nil {
			return err
		}
		if config.Mode != "any_one" && config.Mode != "all" {
			return fmt.Errorf("parallel mode must be any_one or all")
		}
		if len(config.Steps) == 0 || len(config.Steps) > 20 {
			return fmt.Errorf("parallel step requires 1–20 branches")
		}
		keys := map[string]bool{}
		for _, branch := range config.Steps {
			if !workflowFieldName.MatchString(branch.Key) || strings.HasPrefix(branch.Key, "cf.") || keys[branch.Key] {
				return fmt.Errorf("parallel branch keys must be unique identifiers")
			}
			keys[branch.Key] = true
			if strings.TrimSpace(branch.Label) == "" {
				return fmt.Errorf("parallel branch label is required")
			}
			if err := validateApprovalConfig(branch.ApprovalStepConfig); err != nil {
				return err
			}
		}
	case "action":
		var config ActionStepConfig
		if err := decodeWorkflowJSON(step.Config, &config); err != nil {
			return err
		}
		return validateActionStep(config)
	default:
		return fmt.Errorf("unsupported step type %q", step.Type)
	}
	return nil
}

func validateActionStep(action ActionStepConfig) error {
	switch action.Action {
	case "notify":
		var config struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		}
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		if strings.TrimSpace(config.Title) == "" || len(config.Title) > 200 || len(config.Body) > 4000 {
			return fmt.Errorf("notification title is required and content is too long")
		}
	case "update_field":
		var config struct {
			Field string `json:"field"`
			Value any    `json:"value"`
		}
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		if !workflowFieldName.MatchString(config.Field) {
			return fmt.Errorf("invalid update field")
		}
		switch config.Field {
		case "id", "org_id", "workspace_id", "status", "approval_status", "workflow_approval_status":
			return fmt.Errorf("workflow actions cannot update identity, scope or workflow status fields")
		}
	case "create_task":
		var config struct {
			Title    string   `json:"title"`
			Assignee Approver `json:"assignee"`
			DueHours int      `json:"due_hours,omitempty"`
		}
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		if strings.TrimSpace(config.Title) == "" || config.DueHours < 0 || config.DueHours > 8760 {
			return fmt.Errorf("task title and due_hours are invalid")
		}
		return validateApprover(config.Assignee)
	case "webhook":
		var config struct {
			URL       string `json:"url"`
			SecretEnv string `json:"secret_env,omitempty"`
		}
		if err := decodeWorkflowJSON(action.Config, &config); err != nil {
			return err
		}
		if !strings.HasPrefix(strings.ToLower(config.URL), "https://") {
			return fmt.Errorf("webhook URL must use HTTPS")
		}
		if config.SecretEnv != "" && !workflowFieldName.MatchString(config.SecretEnv) {
			return fmt.Errorf("secret_env must name an environment variable, not contain a secret")
		}
	default:
		return fmt.Errorf("unsupported workflow action %q", action.Action)
	}
	return nil
}

func normalizeConditionRecord(record map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range record {
		out[key] = value
	}
	if _, ok := out["amount"]; !ok {
		for _, key := range []string{"total_amount", "total", "target_value", "bill_total", "subtotal"} {
			if value, ok := record[key]; ok {
				out["amount"] = value
				break
			}
		}
	}
	for _, key := range []string{"custom_fields", "cf"} {
		if fields, ok := record[key].(map[string]any); ok {
			for name, value := range fields {
				out["cf."+name] = value
			}
		}
	}
	return out
}

func conditionField(record map[string]any, field string) any {
	return normalizeConditionRecord(record)[field]
}

func emptyValue(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.String:
		return strings.TrimSpace(v.String()) == ""
	case reflect.Array, reflect.Slice, reflect.Map:
		return v.Len() == 0
	}
	return false
}

func numericValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		n, err := v.Float64()
		return n, err == nil
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return n, err == nil
	}
	return 0, false
}

func compareValues(left, right any) int {
	if l, ok := numericValue(left); ok {
		if r, ok := numericValue(right); ok {
			switch {
			case l < r:
				return -1
			case l > r:
				return 1
			default:
				return 0
			}
		}
	}
	layouts := []string{time.RFC3339Nano, "2006-01-02", "15:04:05", "15:04"}
	ls, lok := left.(string)
	rs, rok := right.(string)
	if lok && rok {
		for _, layout := range layouts {
			lt, le := time.Parse(layout, ls)
			rt, re := time.Parse(layout, rs)
			if le == nil && re == nil {
				switch {
				case lt.Before(rt):
					return -1
				case lt.After(rt):
					return 1
				default:
					return 0
				}
			}
		}
	}
	return strings.Compare(fmt.Sprint(left), fmt.Sprint(right))
}

func equalValues(left, right any) bool {
	if compareValues(left, right) == 0 {
		return true
	}
	if lb, ok := left.(bool); ok {
		return fmt.Sprint(lb) == strings.ToLower(fmt.Sprint(right))
	}
	return reflect.DeepEqual(left, right)
}

// EvaluateCondition evaluates all/any groups recursively. An empty condition is
// true. Missing fields compare as nil and can be tested with is_empty.
func EvaluateCondition(condition Condition, record map[string]any) (bool, error) {
	if err := validateCondition(condition); err != nil {
		return false, err
	}
	if len(condition.All) > 0 {
		for _, child := range condition.All {
			matched, err := EvaluateCondition(child, record)
			if err != nil || !matched {
				return false, err
			}
		}
		return true, nil
	}
	if len(condition.Any) > 0 {
		for _, child := range condition.Any {
			matched, err := EvaluateCondition(child, record)
			if err != nil {
				return false, err
			}
			if matched {
				return true, nil
			}
		}
		return false, nil
	}
	if condition.Field == "" {
		return true, nil
	}
	left := conditionField(record, condition.Field)
	if left == nil {
		switch condition.Op {
		case ">", ">=", "<", "<=", "=", "==", "eq", "contains":
			return false, nil
		}
	}
	switch condition.Op {
	case "is_empty":
		return emptyValue(left), nil
	case "in", "not_in":
		values := reflect.ValueOf(condition.Value)
		found := false
		for i := 0; i < values.Len(); i++ {
			if equalValues(left, values.Index(i).Interface()) {
				found = true
				break
			}
		}
		if condition.Op == "not_in" {
			found = !found
		}
		return found, nil
	case "contains":
		if list, ok := left.([]any); ok {
			for _, item := range list {
				if equalValues(item, condition.Value) {
					return true, nil
				}
			}
			return false, nil
		}
		return strings.Contains(strings.ToLower(fmt.Sprint(left)), strings.ToLower(fmt.Sprint(condition.Value))), nil
	case "=", "==", "eq":
		return equalValues(left, condition.Value), nil
	case "!=":
		return !equalValues(left, condition.Value), nil
	}
	comparison := compareValues(left, condition.Value)
	switch condition.Op {
	case ">":
		return comparison > 0, nil
	case ">=":
		return comparison >= 0, nil
	case "<":
		return comparison < 0, nil
	case "<=":
		return comparison <= 0, nil
	default:
		return false, fmt.Errorf("unsupported operator %q", condition.Op)
	}
}
