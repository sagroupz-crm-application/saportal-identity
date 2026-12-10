package handler

import (
	"testing"

	"github.com/google/uuid"
)

func strPtr(s string) *string { return &s }

func TestDescribeAuditUndo(t *testing.T) {
	id := uuid.New()

	cases := []struct {
		name     string
		entity   string
		action   string
		oldVal   *string
		newVal   *string
		entityID *uuid.UUID
		reverted bool
		wantOK   bool
		wantLbl  string
	}{
		{
			name:     "workspace labels update with old map is undoable",
			entity:   "workspace_labels",
			action:   "update",
			oldVal:   strPtr(`{"customer":{"singular":"Client","plural":"Clients"}}`),
			entityID: &id,
			wantOK:   true,
			wantLbl:  "Revert labels",
		},
		{
			name:     "already reverted entry cannot be undone again",
			entity:   "workspace_labels",
			action:   "update",
			oldVal:   strPtr(`{}`),
			entityID: &id,
			reverted: true,
			wantOK:   false,
		},
		{
			name:     "undo entry itself cannot be undone",
			entity:   "role",
			action:   "undo",
			oldVal:   strPtr(`{"name":"Sales Rep"}`),
			entityID: &id,
			wantOK:   false,
		},
		{
			name:     "role delete without base_role legacy payload is rejected",
			entity:   "role",
			action:   "delete",
			oldVal:   strPtr(`{"id":"11111111-1111-1111-1111-111111111111","name":"Custom"}`),
			entityID: &id,
			wantOK:   false,
		},
		{
			name:     "role delete with full RoleDTO snapshot is undoable",
			entity:   "role",
			action:   "delete",
			oldVal:   strPtr(`{"name":"Custom","base_role":"marketing_user","menus":["/dashboard"]}`),
			entityID: &id,
			wantOK:   true,
			wantLbl:  "Restore deleted role",
		},
		{
			name:     "stage update without old snapshot is rejected",
			entity:   "stage_master",
			action:   "update",
			oldVal:   nil,
			entityID: &id,
			wantOK:   false,
		},
		{
			name:     "stage update with old snapshot is undoable",
			entity:   "stage_master",
			action:   "update",
			oldVal:   strPtr(`{"name":"Qualified","percentage":25}`),
			entityID: &id,
			wantOK:   true,
			wantLbl:  "Revert stage",
		},
		{
			name:     "field definition delete with full snapshot is undoable",
			entity:   "field_definition",
			action:   "delete",
			oldVal:   strPtr(`{"entity":"opportunity","name":"po_ref","label":"PO Ref"}`),
			entityID: &id,
			wantOK:   true,
			wantLbl:  "Restore deleted field",
		},
		{
			name:     "redacted snapshot is rejected",
			entity:   "role",
			action:   "update",
			oldVal:   strPtr(`{"name":"[REDACTED]","base_role":"marketing_user"}`),
			entityID: &id,
			wantOK:   false,
		},
		{
			name:     "automation status change with old is_active is undoable",
			entity:   "automation_rule",
			action:   "status_change",
			oldVal:   strPtr(`{"is_active":true}`),
			entityID: &id,
			wantOK:   true,
			wantLbl:  "Revert rule status",
		},
		{
			name:     "number series initial configure with new doc_type is undoable",
			entity:   "number_series",
			action:   "configure",
			oldVal:   nil,
			newVal:   strPtr(`{"document_type":"quotation","prefix":"QT"}`),
			entityID: &id,
			wantOK:   true,
			wantLbl:  "Revert numbering",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lbl, ok := describeAuditUndo(tc.entity, tc.action, tc.oldVal, tc.newVal, tc.entityID, tc.reverted)
			if ok != tc.wantOK {
				t.Fatalf("got ok=%v, want %v (label=%q)", ok, tc.wantOK, lbl)
			}
			if tc.wantOK && lbl != tc.wantLbl {
				t.Fatalf("got label=%q, want %q", lbl, tc.wantLbl)
			}
		})
	}
}
