package handler

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDelegationApplicability(t *testing.T) {
	today := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	from := today.AddDate(0, 0, -1)
	to := today.AddDate(0, 0, 1)
	if !delegationApplies(from, to, nil, "leave_request", true, today) {
		t.Fatal("empty subject list must apply to every subject")
	}
	if !delegationApplies(from, to, []string{"leave_request"}, "leave_request", true, today) {
		t.Fatal("matching subject delegation was not applied")
	}
	if delegationApplies(from, to, []string{"expense_claim"}, "leave_request", true, today) {
		t.Fatal("delegation leaked to an unselected subject")
	}
	if delegationApplies(from, to, nil, "leave_request", false, today) {
		t.Fatal("inactive delegation was applied")
	}
	if delegationApplies(today.AddDate(0, 0, 1), to, nil, "leave_request", true, today) {
		t.Fatal("future delegation was applied")
	}
}

func TestParallelTaskConfiguration(t *testing.T) {
	stepID := uuid.New()
	step := workflowStep{ID: stepID, Type: "parallel", Config: json.RawMessage(`{"mode":"all","steps":[{"key":"finance","label":"Finance","approver":{"type":"role","ref":"Finance"},"mode":"all","sla_hours":24},{"key":"legal","label":"Legal","approver":{"type":"person","ref":"` + uuid.NewString() + `"},"mode":"any_one"}]}`)}
	config, mode, err := taskApprovalConfig(step, "finance")
	if err != nil {
		t.Fatal(err)
	}
	if config.SLAHours != 24 || config.Mode != "all" || mode != "all" {
		t.Fatalf("unexpected pinned parallel configuration: %#v, %s", config, mode)
	}
	if _, _, err := taskApprovalConfig(step, "removed-branch"); err == nil {
		t.Fatal("a task could resolve a branch missing from its pinned definition")
	}
}

func TestConditionStepNavigation(t *testing.T) {
	first, target, last := uuid.New(), uuid.New(), uuid.New()
	steps := []workflowStep{{ID: first, StepOrder: 1}, {ID: target, StepOrder: 2}, {ID: last, StepOrder: 3}}
	if got := stepByID(steps, target.String()); got == nil || got.ID != target {
		t.Fatal("condition target was not resolved in pinned steps")
	}
	if got := nextWorkflowStep(steps, &first); got == nil || got.ID != target {
		t.Fatal("next sequential step is incorrect")
	}
	if got := nextWorkflowStep(steps, &last); got != nil {
		t.Fatal("completed workflow must not have another step")
	}
}

func TestCloneWorkflowVersionRemapsStepsAndBranches(t *testing.T) {
	conditionID, approvalID := uuid.NewString(), uuid.NewString()
	input := workflowDefinitionInput{Subject: "leave_request", Name: "Versioned", Steps: []workflowStepInput{
		{ID: conditionID, StepOrder: 1, Type: "condition", Label: "Check", Config: json.RawMessage(`{"condition":{"field":"days","op":">","value":2},"if_true":"` + approvalID + `","if_false":"end"}`), IsActive: true},
		{ID: approvalID, StepOrder: 2, Type: "approval", Label: "Approve", Config: json.RawMessage(`{"approver":{"type":"reporting_manager"},"mode":"any_one"}`), IsActive: true},
	}}
	clone, err := cloneWorkflowVersion(input)
	if err != nil {
		t.Fatal(err)
	}
	if clone.Steps[0].ID == conditionID || clone.Steps[1].ID == approvalID {
		t.Fatal("new version reused persisted step primary keys")
	}
	var config ConditionStepConfig
	if err := decodeWorkflowJSON(clone.Steps[0].Config, &config); err != nil {
		t.Fatal(err)
	}
	if config.IfTrue != clone.Steps[1].ID || config.IfFalse != "end" {
		t.Fatalf("condition branch was not remapped: %#v", config)
	}
	if input.Steps[0].ID != conditionID || input.Steps[1].ID != approvalID {
		t.Fatal("cloning mutated the pinned source version")
	}
}

func TestApproverValidationAndUniqueResolution(t *testing.T) {
	valid := []Approver{{Type: "reporting_manager"}, {Type: "org_unit_manager"}, {Type: "hierarchy_level", Ref: "L2"}, {Type: "field_user", Ref: "cf.approver"}, {Type: "role", Ref: "Finance"}, {Type: "person", Ref: uuid.NewString()}}
	for _, approver := range valid {
		if err := validateApprover(approver); err != nil {
			t.Fatalf("valid approver rejected: %#v: %v", approver, err)
		}
	}
	a, b := uuid.New(), uuid.New()
	got := uniqueWorkflowUsers([]uuid.UUID{b, a, b, uuid.Nil, a})
	if len(got) != 2 || got[0] != a && got[0] != b {
		t.Fatalf("approver deduplication failed: %v", got)
	}
}
