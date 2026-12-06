package handler

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestNormalizeAutomationRuleDefaults(t *testing.T) {
	input := automationRuleInput{
		Name: "  Notify requester  ", TriggerEvent: " LEAVE.APPROVED ",
		Actions: []automationAction{{Action: "notify", Config: json.RawMessage(`{"title":"Leave approved","body":"Your leave is approved."}`)}},
	}
	if err := normalizeAutomationRule(&input); err != nil {
		t.Fatalf("valid automation rejected: %v", err)
	}
	if input.Name != "Notify requester" || input.TriggerEvent != "leave.approved" {
		t.Fatalf("normalization failed: %+v", input)
	}
	if input.MaxAttempts != 5 || input.IsActive == nil || !*input.IsActive {
		t.Fatalf("defaults not applied: %+v", input)
	}
}

func TestAutomationRuleRejectsInvalidConfiguration(t *testing.T) {
	validActions := func() []automationAction {
		return []automationAction{{Action: "notify", Config: json.RawMessage(`{"title":"Update"}`)}}
	}
	tests := []struct {
		name  string
		input automationRuleInput
	}{
		{"missing name", automationRuleInput{TriggerEvent: "claim.submitted", Actions: validActions()}},
		{"unknown event", automationRuleInput{Name: "Bad event", TriggerEvent: "user.deleted", Actions: validActions()}},
		{"no actions", automationRuleInput{Name: "No actions", TriggerEvent: "claim.submitted"}},
		{"retry below range", automationRuleInput{Name: "Retries", TriggerEvent: "claim.submitted", Actions: validActions(), MaxAttempts: -1}},
		{"retry above range", automationRuleInput{Name: "Retries", TriggerEvent: "claim.submitted", Actions: validActions(), MaxAttempts: 11}},
		{"unsafe condition field", automationRuleInput{Name: "Unsafe", TriggerEvent: "claim.submitted", Conditions: Condition{Field: "amount;DROP TABLE users", Op: ">", Value: 1}, Actions: validActions()}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := normalizeAutomationRule(&test.input); err == nil {
				t.Fatal("invalid automation configuration accepted")
			}
		})
	}
}

func TestAutomationFieldSafety(t *testing.T) {
	for _, field := range []string{"id", "org_id", "workspace_id", "status", "approval_status", "workflow_approval_status", "stage_id", "created_at", "updated_at", "name;DROP TABLE users", "cf.bad-name", ""} {
		if err := validateAutomationField(field); err == nil {
			t.Errorf("unsafe target field accepted: %q", field)
		}
	}
	for _, field := range []string{"remarks", "salesperson_id", "cf.automation_owner"} {
		if err := validateAutomationField(field); err != nil {
			t.Errorf("safe target field rejected: %q: %v", field, err)
		}
	}
}

func TestAutomationActionsAreStrictAndComplete(t *testing.T) {
	valid := []automationAction{
		{Action: "notify", Config: json.RawMessage(`{"title":"Notice","body":"Done","recipient":{"type":"reporting_manager"}}`)},
		{Action: "update_field", Config: json.RawMessage(`{"field":"cf.note","value":"created"}`)},
		{Action: "create_task", Config: json.RawMessage(`{"title":"Follow up","assignee":{"type":"person","ref":"00000000-0000-0000-0000-000000000001"},"due_hours":24}`)},
		{Action: "assign_user", Config: json.RawMessage(`{"field":"cf.owner","assignee":{"type":"role","ref":"manager"}}`)},
		{Action: "webhook", Config: json.RawMessage(`{"url":"https://hooks.example.com/sa","secret_env":"SA_WEBHOOK_SECRET"}`)},
	}
	for _, action := range valid {
		if err := validateAutomationAction(action); err != nil {
			t.Errorf("valid %s action rejected: %v", action.Action, err)
		}
	}
	invalid := []automationAction{
		{Action: "delete_record", Config: json.RawMessage(`{}`)},
		{Action: "notify", Config: json.RawMessage(`{"title":"Notice","password":"do-not-accept"}`)},
		{Action: "create_task", Config: json.RawMessage(`{"title":"Task","assignee":{"type":"person","ref":"00000000-0000-0000-0000-000000000001","script":"x"}}`)},
		{Action: "update_field", Config: json.RawMessage(`{"field":"status","value":"approved"}`)},
		{Action: "assign_user", Config: json.RawMessage(`{"field":"cf.owner","assignee":{"type":"role","ref":""}}`)},
	}
	for _, action := range invalid {
		if err := validateAutomationAction(action); err == nil {
			t.Errorf("invalid action accepted: %s", string(action.Config))
		}
	}
	var root automationRuleInput
	if err := decodeWorkflowJSON([]byte(`{"name":"Rule","trigger_event":"claim.submitted","token":"secret"}`), &root); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("unknown root JSON property was not rejected clearly: %v", err)
	}
}

func TestAutomationWebhookValidation(t *testing.T) {
	for _, config := range []automationWebhookConfig{
		{URL: "http://hooks.example.com/sa", SecretEnv: "SECRET"},
		{URL: "https://user:password@hooks.example.com/sa", SecretEnv: "SECRET"},
		{URL: "https://hooks.example.com/sa#fragment", SecretEnv: "SECRET"},
		{URL: "https:///missing-host", SecretEnv: "SECRET"},
		{URL: "https://hooks.example.com/sa", SecretEnv: "actual-secret-value!"},
		{URL: "https://hooks.example.com/sa", SecretEnv: "1_INVALID"},
	} {
		if err := validateAutomationWebhook(config); err == nil {
			t.Errorf("unsafe webhook accepted: %+v", config)
		}
	}
	if err := validateAutomationWebhook(automationWebhookConfig{URL: "https://hooks.example.com/sa?source=portal", SecretEnv: "SA_WEBHOOK_SECRET"}); err != nil {
		t.Fatalf("valid webhook rejected: %v", err)
	}
}

func TestAutomationBackoffAndSignature(t *testing.T) {
	for attempt, want := range map[int]time.Duration{-2: 2 * time.Second, 1: 2 * time.Second, 2: 4 * time.Second, 3: 8 * time.Second, 8: 256 * time.Second, 9: 5 * time.Minute, 100: 5 * time.Minute} {
		if got := automationBackoff(attempt); got != want {
			t.Errorf("attempt %d: got %s, want %s", attempt, got, want)
		}
	}
	const want = "sha256=f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8"
	if got := automationSignature("key", []byte("The quick brown fox jumps over the lazy dog")); got != want {
		t.Fatalf("unexpected HMAC signature: %s", got)
	}
}
