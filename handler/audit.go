// Package handler — audit.go: audit trail query and reversible Undo actions.
// Every write-side service appends rows via services.Pool.Audit; this endpoint
// exposes them with actor/entity filters and safe revert support.
package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"identity/services"
)

func auditJSONOutput(value *string) *string {
	if value == nil {
		return nil
	}
	redacted := services.RedactAuditJSON(*value)
	if redacted == "" {
		return nil
	}
	return &redacted
}

type auditEntry struct {
	ID       int64
	OrgID    uuid.UUID
	Entity   string
	EntityID *uuid.UUID
	Action   string
	OldRaw   string
	NewRaw   string
}

type auditUndoHandler struct {
	Label string
	Can   func(entry auditEntry) bool
	Apply func(ctx context.Context, tx services.Querier, entry auditEntry) error
}

var auditUndoRegistry = map[string]auditUndoHandler{
	"workspace_labels:update": {
		Label: "Revert labels",
		Can:   canUndoLabelsUpdate,
		Apply: undoLabelsUpdate,
	},
	"role:create": {
		Label: "Remove created role",
		Can:   hasEntityID,
		Apply: undoRoleCreate,
	},
	"role:update": {
		Label: "Revert role",
		Can:   canUndoRoleSnapshot,
		Apply: undoRoleUpdate,
	},
	"role:delete": {
		Label: "Restore deleted role",
		Can:   canUndoRoleDelete,
		Apply: undoRoleDelete,
	},
	"automation_rule:create": {
		Label: "Remove created rule",
		Can:   hasEntityID,
		Apply: undoAutomationCreate,
	},
	"automation_rule:update": {
		Label: "Revert rule",
		Can:   canUndoAutomationUpdate,
		Apply: undoAutomationUpdate,
	},
	"automation_rule:status_change": {
		Label: "Revert rule status",
		Can:   canUndoAutomationStatus,
		Apply: undoAutomationStatus,
	},
	"number_series:configure": {
		Label: "Revert numbering",
		Can:   canUndoNumberSeries,
		Apply: undoNumberSeries,
	},
	"stage_master:create": {
		Label: "Remove created stage",
		Can:   hasEntityID,
		Apply: undoStageCreate,
	},
	"stage_master:update": {
		Label: "Revert stage",
		Can:   canUndoStageSnapshot,
		Apply: undoStageUpdate,
	},
	"stage_master:delete": {
		Label: "Restore deleted stage",
		Can:   canUndoStageSnapshot,
		Apply: undoStageDelete,
	},
	"field_definition:create": {
		Label: "Remove created field",
		Can:   hasEntityID,
		Apply: undoFieldCreate,
	},
	"field_definition:update": {
		Label: "Revert field",
		Can:   canUndoFieldSnapshot,
		Apply: undoFieldUpdate,
	},
	"field_definition:delete": {
		Label: "Restore deleted field",
		Can:   canUndoFieldSnapshot,
		Apply: undoFieldDelete,
	},
}

func describeAuditUndo(entity, action string, oldVal, newVal *string, entityID *uuid.UUID, reverted bool) (string, bool) {
	if reverted || action == "undo" {
		return "", false
	}
	spec, ok := auditUndoRegistry[entity+":"+action]
	if !ok {
		return "", false
	}
	entry := auditEntry{Entity: entity, EntityID: entityID, Action: action}
	if oldVal != nil {
		entry.OldRaw = *oldVal
	}
	if newVal != nil {
		entry.NewRaw = *newVal
	}
	if strings.Contains(entry.OldRaw, "[REDACTED]") {
		return "", false
	}
	if !spec.Can(entry) {
		return "", false
	}
	return spec.Label, true
}

func hasEntityID(entry auditEntry) bool { return entry.EntityID != nil }

func hasJSONKey(raw, key string) bool {
	if raw == "" {
		return false
	}
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil || m == nil {
		return false
	}
	_, ok := m[key]
	return ok
}

func canUndoLabelsUpdate(entry auditEntry) bool {
	if entry.OldRaw == "" {
		return false
	}
	var old map[string]labelValue
	return json.Unmarshal([]byte(entry.OldRaw), &old) == nil
}

func undoLabelsUpdate(ctx context.Context, tx services.Querier, entry auditEntry) error {
	var old map[string]labelValue
	if err := json.Unmarshal([]byte(entry.OldRaw), &old); err != nil {
		return services.BadRequest("invalid label audit snapshot")
	}
	if _, err := tx.Exec(ctx, `DELETE FROM workspace_labels WHERE workspace_id=client_workspace_id($1) AND key=ANY($2)`,
		entry.OrgID, labelKeys()); err != nil {
		return err
	}
	for _, key := range labelKeys() {
		value, ok := old[key]
		if !ok {
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO workspace_labels (workspace_id,key,singular,plural)
			VALUES (client_workspace_id($1),$2,$3,$4)
			ON CONFLICT (workspace_id,key) DO UPDATE SET
				singular=EXCLUDED.singular,plural=EXCLUDED.plural,updated_at=now()`,
			entry.OrgID, key, value.Singular, value.Plural); err != nil {
			return err
		}
	}
	return nil
}

func canUndoRoleSnapshot(entry auditEntry) bool {
	if entry.EntityID == nil || entry.OldRaw == "" {
		return false
	}
	var old RoleDTO
	return json.Unmarshal([]byte(entry.OldRaw), &old) == nil && strings.TrimSpace(old.Name) != ""
}

func canUndoRoleDelete(entry auditEntry) bool {
	if !canUndoRoleSnapshot(entry) {
		return false
	}
	var old RoleDTO
	_ = json.Unmarshal([]byte(entry.OldRaw), &old)
	return old.BaseRole.Valid()
}

func undoRoleCreate(ctx context.Context, tx services.Querier, entry auditEntry) error {
	var isSystem bool
	var assigned int
	if err := tx.QueryRow(ctx, `SELECT is_system,(SELECT count(*) FROM users WHERE role_id=$1)
		FROM roles WHERE id=$1 AND workspace_id=client_workspace_id($2)`, *entry.EntityID, entry.OrgID).
		Scan(&isSystem, &assigned); err != nil {
		return services.NotFound("role no longer exists")
	}
	if isSystem {
		return services.BadRequest("system roles cannot be removed")
	}
	if assigned > 0 {
		return services.Conflict("role is assigned to users — reassign them before undoing")
	}
	_, err := tx.Exec(ctx, `DELETE FROM roles WHERE id=$1 AND workspace_id=client_workspace_id($2)`, *entry.EntityID, entry.OrgID)
	return err
}

func undoRoleUpdate(ctx context.Context, tx services.Querier, entry auditEntry) error {
	var old RoleDTO
	if err := json.Unmarshal([]byte(entry.OldRaw), &old); err != nil {
		return services.BadRequest("invalid role audit snapshot")
	}
	menusJSON, _ := json.Marshal(nonNilStrings(old.Menus))
	var scopesParam any
	if hasJSONKey(entry.OldRaw, "data_scopes") {
		b, _ := json.Marshal(nonNilScopeMap(old.DataScopes))
		scopesParam = string(b)
	}
	tag, err := tx.Exec(ctx, `UPDATE roles SET name=$2,description=$3,base_role=COALESCE(NULLIF($4::text,'')::user_role,base_role),
		menus=$5::jsonb,data_scopes=COALESCE($6::jsonb,data_scopes),updated_at=now()
		WHERE id=$1 AND workspace_id=client_workspace_id($7)`,
		*entry.EntityID, old.Name, old.Description, old.BaseRole, string(menusJSON), scopesParam, entry.OrgID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return services.NotFound("role not found")
	}
	if hasJSONKey(entry.OldRaw, "permissions") {
		return replaceRolePermissions(ctx, tx, entry.OrgID, *entry.EntityID, nonNilStrings(old.Permissions))
	}
	return nil
}

func undoRoleDelete(ctx context.Context, tx services.Querier, entry auditEntry) error {
	var old RoleDTO
	if err := json.Unmarshal([]byte(entry.OldRaw), &old); err != nil || !old.BaseRole.Valid() {
		return services.BadRequest("incomplete deleted role snapshot")
	}
	menusJSON, _ := json.Marshal(nonNilStrings(old.Menus))
	scopesJSON, _ := json.Marshal(nonNilScopeMap(old.DataScopes))
	if _, err := tx.Exec(ctx, `INSERT INTO roles(id,workspace_id,name,description,base_role,menus,data_scopes)
		VALUES($1,client_workspace_id($2),$3,$4,$5,$6::jsonb,COALESCE(NULLIF($7,'{}')::jsonb,'{}'::jsonb))`,
		*entry.EntityID, entry.OrgID, old.Name, old.Description, old.BaseRole, string(menusJSON), string(scopesJSON)); err != nil {
		return err
	}
	if hasJSONKey(entry.OldRaw, "permissions") {
		return replaceRolePermissions(ctx, tx, entry.OrgID, *entry.EntityID, nonNilStrings(old.Permissions))
	}
	return nil
}

func undoAutomationCreate(ctx context.Context, tx services.Querier, entry auditEntry) error {
	tag, err := tx.Exec(ctx, `DELETE FROM automation_rule WHERE id=$1 AND org_id=$2`, *entry.EntityID, entry.OrgID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return services.NotFound("automation rule no longer exists")
	}
	return nil
}

func canUndoAutomationUpdate(entry auditEntry) bool {
	if entry.EntityID == nil || entry.OldRaw == "" {
		return false
	}
	return hasJSONKey(entry.OldRaw, "name") && hasJSONKey(entry.OldRaw, "trigger_event")
}

func undoAutomationUpdate(ctx context.Context, tx services.Querier, entry auditEntry) error {
	var old struct {
		Name         string `json:"name"`
		TriggerEvent string `json:"trigger_event"`
		IsActive     bool   `json:"is_active"`
	}
	if err := json.Unmarshal([]byte(entry.OldRaw), &old); err != nil {
		return services.BadRequest("invalid automation audit snapshot")
	}
	tag, err := tx.Exec(ctx, `UPDATE automation_rule SET name=$3,trigger_event=$4,is_active=$5,updated_at=now() WHERE id=$1 AND org_id=$2`,
		*entry.EntityID, entry.OrgID, old.Name, old.TriggerEvent, old.IsActive)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return services.NotFound("automation rule not found")
	}
	return nil
}

func canUndoAutomationStatus(entry auditEntry) bool {
	return entry.EntityID != nil && hasJSONKey(entry.OldRaw, "is_active")
}

func undoAutomationStatus(ctx context.Context, tx services.Querier, entry auditEntry) error {
	var old struct {
		IsActive bool `json:"is_active"`
	}
	if err := json.Unmarshal([]byte(entry.OldRaw), &old); err != nil {
		return services.BadRequest("invalid automation status snapshot")
	}
	tag, err := tx.Exec(ctx, `UPDATE automation_rule SET is_active=$3,updated_at=now() WHERE id=$1 AND org_id=$2`,
		*entry.EntityID, entry.OrgID, old.IsActive)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return services.NotFound("automation rule not found")
	}
	return nil
}

func canUndoNumberSeries(entry auditEntry) bool {
	return (entry.OldRaw != "" && hasJSONKey(entry.OldRaw, "document_type")) ||
		(entry.EntityID != nil && hasJSONKey(entry.NewRaw, "document_type"))
}

func undoNumberSeries(ctx context.Context, tx services.Querier, entry auditEntry) error {
	if entry.OldRaw == "" || !hasJSONKey(entry.OldRaw, "document_type") {
		tag, err := tx.Exec(ctx, `DELETE FROM number_series WHERE id=$1 AND workspace_id=client_workspace_id($2)`,
			*entry.EntityID, entry.OrgID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return services.NotFound("number series no longer exists")
		}
		return nil
	}
	var old numberSeries
	if err := json.Unmarshal([]byte(entry.OldRaw), &old); err != nil {
		return services.BadRequest("invalid number series snapshot")
	}
	_, err := tx.Exec(ctx, `INSERT INTO number_series
		(workspace_id,document_type,prefix,company_code,padding,next_value,reset_policy,format_template,is_active)
		VALUES(client_workspace_id($1),$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT(workspace_id,document_type) DO UPDATE SET
		prefix=EXCLUDED.prefix,company_code=EXCLUDED.company_code,padding=EXCLUDED.padding,
		next_value=EXCLUDED.next_value,reset_policy=EXCLUDED.reset_policy,
		format_template=EXCLUDED.format_template,is_active=EXCLUDED.is_active,updated_at=now()`,
		entry.OrgID, old.DocumentType, old.Prefix, old.CompanyCode, old.Padding,
		old.NextValue, old.ResetPolicy, old.FormatTemplate, old.IsActive)
	return err
}

func canUndoStageSnapshot(entry auditEntry) bool {
	if entry.EntityID == nil || entry.OldRaw == "" {
		return false
	}
	var old StageDTO
	return json.Unmarshal([]byte(entry.OldRaw), &old) == nil && strings.TrimSpace(old.Name) != ""
}

func undoStageCreate(ctx context.Context, tx services.Querier, entry auditEntry) error {
	var used int
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM projects WHERE stage_id=$1)
		FROM stage_master WHERE id=$1 AND workspace_id=client_workspace_id($2)`, *entry.EntityID, entry.OrgID).Scan(&used); err != nil {
		return services.NotFound("stage no longer exists")
	}
	if used > 0 {
		return services.Conflict("stage is used by opportunities — deactivate it instead")
	}
	_, err := tx.Exec(ctx, `DELETE FROM stage_master WHERE id=$1 AND workspace_id=client_workspace_id($2)`, *entry.EntityID, entry.OrgID)
	return err
}

func undoStageUpdate(ctx context.Context, tx services.Querier, entry auditEntry) error {
	var old StageDTO
	if err := json.Unmarshal([]byte(entry.OldRaw), &old); err != nil {
		return services.BadRequest("invalid stage snapshot")
	}
	reqJSON, _ := json.Marshal(nonNilStrings(old.RequiredFields))
	rolesJSON, _ := json.Marshal(nonNilStrings(old.AllowedRoles))
	tag, err := tx.Exec(ctx, `UPDATE stage_master SET name=$2,percentage=$3,sort_order=$4,outcome=$5,
		colour=$6,is_terminal=$7,required_fields=$8::jsonb,allowed_roles=$9::jsonb,is_active=$10,updated_at=now()
		WHERE id=$1 AND workspace_id=client_workspace_id($11)`,
		*entry.EntityID, old.Name, old.Percentage, old.SortOrder, old.Outcome, old.Colour, old.IsTerminal, string(reqJSON), string(rolesJSON), old.IsActive, entry.OrgID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return services.NotFound("stage not found")
	}
	return nil
}

func undoStageDelete(ctx context.Context, tx services.Querier, entry auditEntry) error {
	var old StageDTO
	if err := json.Unmarshal([]byte(entry.OldRaw), &old); err != nil {
		return services.BadRequest("invalid deleted stage snapshot")
	}
	reqJSON, _ := json.Marshal(nonNilStrings(old.RequiredFields))
	rolesJSON, _ := json.Marshal(nonNilStrings(old.AllowedRoles))
	_, err := tx.Exec(ctx, `INSERT INTO stage_master(id,workspace_id,name,percentage,sort_order,outcome,colour,is_terminal,required_fields,allowed_roles,is_active)
		VALUES($1,client_workspace_id($2),$3,$4,$5,$6,$7,$8,$9::jsonb,$10::jsonb,$11)`,
		*entry.EntityID, entry.OrgID, old.Name, old.Percentage, old.SortOrder, old.Outcome, old.Colour, old.IsTerminal, string(reqJSON), string(rolesJSON), old.IsActive)
	return err
}

func canUndoFieldSnapshot(entry auditEntry) bool {
	if entry.EntityID == nil || entry.OldRaw == "" {
		return false
	}
	var old fieldDefinition
	return json.Unmarshal([]byte(entry.OldRaw), &old) == nil && old.Name != "" && old.Entity != ""
}

func undoFieldCreate(ctx context.Context, tx services.Querier, entry auditEntry) error {
	tag, err := tx.Exec(ctx, `DELETE FROM field_definitions WHERE id=$1 AND workspace_id=client_workspace_id($2)`, *entry.EntityID, entry.OrgID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return services.NotFound("field definition no longer exists")
	}
	return nil
}

func undoFieldUpdate(ctx context.Context, tx services.Querier, entry auditEntry) error {
	var old fieldDefinition
	if err := json.Unmarshal([]byte(entry.OldRaw), &old); err != nil {
		return services.BadRequest("invalid field definition snapshot")
	}
	options, _ := json.Marshal(nonNilStrings(old.Options))
	rules, _ := json.Marshal(nonNilAnyMap(old.ValidationRules))
	condition, _ := json.Marshal(nonNilAnyMap(old.ConditionalVisibility))
	tag, err := tx.Exec(ctx, `UPDATE field_definitions SET label=$3,options=$4::jsonb,required=$5,section=$6,default_value=$7::jsonb,
		validation_rules=$8::jsonb,conditional_visibility=$9::jsonb,lookup_entity=NULLIF($10,''),formula=NULLIF($11,''),sort_order=$12,is_active=$13,updated_at=now()
		WHERE id=$1 AND workspace_id=client_workspace_id($2)`,
		*entry.EntityID, entry.OrgID, old.Label, string(options), old.Required, old.Section, nullableJSON(old.DefaultValue), string(rules), string(condition), old.LookupEntity, old.Formula, old.SortOrder, old.IsActive)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return services.NotFound("field definition not found")
	}
	return nil
}

func undoFieldDelete(ctx context.Context, tx services.Querier, entry auditEntry) error {
	var old fieldDefinition
	if err := json.Unmarshal([]byte(entry.OldRaw), &old); err != nil {
		return services.BadRequest("invalid deleted field definition snapshot")
	}
	options, _ := json.Marshal(nonNilStrings(old.Options))
	rules, _ := json.Marshal(nonNilAnyMap(old.ValidationRules))
	condition, _ := json.Marshal(nonNilAnyMap(old.ConditionalVisibility))
	_, err := tx.Exec(ctx, `INSERT INTO field_definitions(id,workspace_id,org_id,entity,name,label,field_type,options,required,section,default_value,validation_rules,conditional_visibility,lookup_entity,formula,sort_order,is_active)
		SELECT $1,client_workspace_id($2),$2,$3,$4,$5,$6,$7::jsonb,$8,$9,$10::jsonb,$11::jsonb,$12::jsonb,NULLIF($13,''),NULLIF($14,''),$15,$16`,
		*entry.EntityID, entry.OrgID, old.Entity, old.Name, old.Label, old.FieldType, string(options), old.Required, old.Section, nullableJSON(old.DefaultValue), string(rules), string(condition), old.LookupEntity, old.Formula, old.SortOrder, old.IsActive)
	return err
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func nonNilScopeMap(v map[string]string) map[string]string {
	if v == nil {
		return map[string]string{}
	}
	return v
}

func nonNilAnyMap(v map[string]any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	return v
}

// ListAudit returns audit rows newest-first with Undo eligibility metadata.
func (h *Handler) ListAudit(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	pg := services.ParsePage(r)
	q := r.URL.Query()
	rows, err := h.DB.Query(r.Context(), `
		SELECT a.id, a.at, a.entity, a.entity_id, a.action, a.actor_id,
		       COALESCE(u.name,''), a.old_val::text, a.new_val::text, host(a.ip_address),
		       CASE WHEN a.action = 'undo' THEN false
		            ELSE EXISTS(
		                SELECT 1 FROM audit_logs rev
		                WHERE org_in_subtree(rev.org_id, $1)
		                  AND rev.action = 'undo'
		                  AND (rev.new_val->>'reverted_audit_id') = a.id::text
		            )
		       END AS reverted
		FROM audit_logs a
		LEFT JOIN users u ON u.id = a.actor_id
		WHERE org_in_subtree(a.org_id, $1)
		  AND ($2::text = '' OR a.entity = $2)
		  AND ($3::text = '' OR a.entity_id = NULLIF($3,'')::uuid)
		  AND ($4::text = '' OR a.actor_id = NULLIF($4,'')::uuid)
		  AND ($5::text = '' OR a.action ILIKE '%' || $5 || '%')
		  AND ($6::text = '' OR a.at::date >= $6::date)
		  AND ($7::text = '' OR a.at::date <= $7::date)
		ORDER BY a.at DESC, a.id DESC LIMIT $8 OFFSET $9`,
		p.OrgID, q.Get("entity"), q.Get("entity_id"), q.Get("actor_id"),
		q.Get("action"), q.Get("from"), q.Get("to"), pg.Limit, pg.Offset)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var at time.Time
		var entity string
		var entityID, actorID *uuid.UUID
		var action, actorName string
		var oldVal, newVal, ipAddress *string
		var reverted bool
		if err := rows.Scan(&id, &at, &entity, &entityID, &action, &actorID,
			&actorName, &oldVal, &newVal, &ipAddress, &reverted); err != nil {
			services.Error(w, r, err)
			return
		}
		redactedOld := auditJSONOutput(oldVal)
		redactedNew := auditJSONOutput(newVal)
		undoLabel, undoable := describeAuditUndo(entity, action, redactedOld, redactedNew, entityID, reverted)
		out = append(out, map[string]any{
			"id": id, "at": at, "entity": entity, "entity_id": entityID,
			"action": action, "actor_id": actorID, "actor_name": actorName,
			"old_val": redactedOld, "new_val": redactedNew, "ip_address": ipAddress,
			"reverted": reverted, "undoable": undoable, "undo_label": undoLabel,
		})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// UndoAudit reverts a supported audited configuration change inside an org transaction
// and appends an immutable "undo" audit entry referencing the original audit row.
func (h *Handler) UndoAudit(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	auditID, err := strconv.ParseInt(services.IDFromPath(r, "id"), 10, 64)
	if err != nil || auditID <= 0 {
		services.Error(w, r, services.BadRequest("invalid audit log id"))
		return
	}

	var entry auditEntry
	var undoLabel string
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		var alreadyReverted bool
		if err := tx.QueryRow(r.Context(), `
			SELECT a.id, a.org_id, a.entity, a.entity_id, a.action,
			       COALESCE(a.old_val::text, ''), COALESCE(a.new_val::text, ''),
			       EXISTS(
			           SELECT 1 FROM audit_logs rev
			           WHERE org_in_subtree(rev.org_id, $2)
			             AND rev.action = 'undo'
			             AND (rev.new_val->>'reverted_audit_id') = a.id::text
			       )
			FROM audit_logs a
			WHERE a.id = $1 AND org_in_subtree(a.org_id, $2)
			FOR UPDATE OF a`, auditID, p.OrgID).
			Scan(&entry.ID, &entry.OrgID, &entry.Entity, &entry.EntityID, &entry.Action, &entry.OldRaw, &entry.NewRaw, &alreadyReverted); err != nil {
			return services.NotFound("audit log entry not found")
		}
		if alreadyReverted {
			return services.Conflict("this change has already been reverted")
		}
		var ok bool
		undoLabel, ok = describeAuditUndo(entry.Entity, entry.Action, &entry.OldRaw, &entry.NewRaw, entry.EntityID, false)
		if !ok {
			return services.BadRequest("this audit entry does not support automatic undo")
		}
		return auditUndoRegistry[entry.Entity+":"+entry.Action].Apply(r.Context(), tx, entry)
	})
	if err != nil {
		var apiErr *services.APIError
		if errors.As(err, &apiErr) {
			services.Error(w, r, err)
			return
		}
		if strings.Contains(err.Error(), "duplicate key") {
			services.Error(w, r, services.Conflict("cannot undo because a conflicting record already exists"))
			return
		}
		services.Error(w, r, err)
		return
	}

	targetID := entry.OrgID
	if entry.EntityID != nil {
		targetID = *entry.EntityID
	}
	undoMeta, _ := json.Marshal(map[string]any{
		"reverted_audit_id": entry.ID,
		"reverted_action":   entry.Action,
		"undo_label":        undoLabel,
		"restored":          json.RawMessage(fallbackJSONObject(entry.OldRaw)),
	})
	h.DB.Audit(r.Context(), entry.OrgID, p.UserID, entry.Entity, targetID, "undo", entry.NewRaw, string(undoMeta))
	services.JSON(w, http.StatusOK, map[string]any{
		"status":            "reverted",
		"reverted_audit_id": entry.ID,
		"entity":            entry.Entity,
		"undo_label":        undoLabel,
	})
}

func fallbackJSONObject(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return trimmed
	}
	return "{}"
}
