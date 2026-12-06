package handler

import (
	"encoding/json"
	"testing"
)

func TestEvaluateCondition(t *testing.T) {
	record := map[string]any{
		"target_value": 600000.0, "department": "Sales", "active": true,
		"custom_fields": map[string]any{"region": "South", "approver": "u1", "count": 3.0},
		"tags":          []any{"priority", "enterprise"}, "blank": " ",
	}
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{"amount alias", `{"all":[{"field":"amount","op":">=","value":500000}]}`, true},
		{"nested any", `{"all":[{"field":"department","op":"=","value":"Sales"},{"any":[{"field":"cf.region","op":"=","value":"North"},{"field":"cf.count","op":">","value":2}]}]}`, true},
		{"not equal", `{"field":"department","op":"!=","value":"Finance"}`, true},
		{"in", `{"field":"cf.region","op":"in","value":["North","South"]}`, true},
		{"not in", `{"field":"cf.region","op":"not_in","value":["North"]}`, true},
		{"contains array", `{"field":"tags","op":"contains","value":"priority"}`, true},
		{"contains text", `{"field":"department","op":"contains","value":"ale"}`, true},
		{"empty", `{"field":"blank","op":"is_empty"}`, true},
		{"empty group", `{}`, true},
		{"numeric custom field", `{"field":"cf.count","op":"<=","value":3}`, true},
		{"date comparison", `{"field":"close_date","op":">","value":"2026-01-01"}`, false},
		{"boolean comparison", `{"field":"active","op":"=","value":true}`, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var condition Condition
			if err := json.Unmarshal([]byte(test.raw), &condition); err != nil {
				t.Fatal(err)
			}
			got, err := EvaluateCondition(condition, record)
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("got %v, want %v", got, test.want)
			}
		})
	}
}

func TestConditionRejectsUnsafeOrInvalidConfig(t *testing.T) {
	for _, raw := range []string{
		`{"field":"amount;DROP TABLE users","op":">","value":1}`,
		`{"field":"amount","op":"exec","value":"x"}`,
		`{"field":"amount","op":"in","value":"not-an-array"}`,
		`{"all":[{"field":"amount","op":">","value":1}],"field":"amount","op":">","value":1}`,
	} {
		var condition Condition
		_ = json.Unmarshal([]byte(raw), &condition)
		if _, err := EvaluateCondition(condition, map[string]any{"amount": 10}); err == nil {
			t.Fatalf("unsafe condition accepted: %s", raw)
		}
	}
}

func TestStrictWorkflowConfig(t *testing.T) {
	var approval ApprovalStepConfig
	if err := decodeWorkflowJSON([]byte(`{"approver":{"type":"role","ref":"manager"},"mode":"any_one","password":"secret"}`), &approval); err == nil {
		t.Fatal("unknown approval property accepted")
	}
	if err := decodeWorkflowJSON([]byte(`{"approver":{"type":"role","ref":"manager","script":"x"},"mode":"any_one"}`), &approval); err == nil {
		t.Fatal("unknown approver property accepted")
	}
	valid := workflowStepInput{StepOrder: 1, Type: "approval", Label: "Manager", Config: []byte(`{"approver":{"type":"reporting_manager"},"mode":"any_one","sla_hours":24,"on_sla_breach":"escalate","escalate_to":{"type":"role","ref":"md"}}`)}
	if err := validateWorkflowStep(valid, map[string]bool{}); err != nil {
		t.Fatalf("valid approval rejected: %v", err)
	}
	valid.Type = "action"
	valid.Config = []byte(`{"action":"webhook","config":{"url":"http://example.com"}}`)
	if err := validateWorkflowStep(valid, map[string]bool{}); err == nil {
		t.Fatal("non-HTTPS webhook accepted")
	}
}
