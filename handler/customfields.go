// Package handler — customfields.go: workspace-owned extension definitions.
package handler

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"identity/services"
)

var fieldNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)
var validFieldEntities = map[string]bool{"lead": true, "opportunity": true, "user": true, "expense_claim": true, "visit": true, "customer": true, "product": true, "quotation": true, "order": true, "leave_request": true}
var validFieldTypes = map[string]bool{"text": true, "textarea": true, "number": true, "date": true, "time": true, "datetime": true, "select": true, "multiselect": true, "boolean": true, "url": true, "currency": true, "file": true, "lookup": true, "user": true, "formula": true}
var validLookupEntities = map[string]bool{"user": true, "customer": true, "product": true}
var validConditionOperators = map[string]bool{"equals": true, "not_equals": true, "in": true, "not_in": true, "contains": true, "empty": true, "not_empty": true, "gt": true, "gte": true, "lt": true, "lte": true}

type fieldDefinition struct {
	ID                    uuid.UUID      `json:"id"`
	Entity                string         `json:"entity"`
	Name                  string         `json:"name"`
	Label                 string         `json:"label"`
	FieldType             string         `json:"field_type"`
	Options               []string       `json:"options"`
	Required              bool           `json:"required"`
	Section               string         `json:"section"`
	DefaultValue          any            `json:"default_value"`
	ValidationRules       map[string]any `json:"validation_rules"`
	ConditionalVisibility map[string]any `json:"conditional_visibility"`
	LookupEntity          string         `json:"lookup_entity,omitempty"`
	Formula               string         `json:"formula,omitempty"`
	SortOrder             int            `json:"sort_order"`
	IsActive              bool           `json:"is_active"`
}

type fieldDefinitionRequest struct {
	Entity                string          `json:"entity"`
	Name                  string          `json:"name"`
	Label                 string          `json:"label"`
	FieldType             string          `json:"field_type"`
	Options               []string        `json:"options"`
	Required              bool            `json:"required"`
	Section               string          `json:"section"`
	DefaultValue          json.RawMessage `json:"default_value"`
	ValidationRules       map[string]any  `json:"validation_rules"`
	ConditionalVisibility map[string]any  `json:"conditional_visibility"`
	LookupEntity          string          `json:"lookup_entity"`
	Formula               string          `json:"formula"`
	SortOrder             int             `json:"sort_order"`
}

type fieldDefinitionPatch struct {
	Label                 *string         `json:"label"`
	Options               *[]string       `json:"options"`
	Required              *bool           `json:"required"`
	Section               *string         `json:"section"`
	DefaultValue          json.RawMessage `json:"default_value"`
	ValidationRules       map[string]any  `json:"validation_rules"`
	ConditionalVisibility map[string]any  `json:"conditional_visibility"`
	LookupEntity          *string         `json:"lookup_entity"`
	Formula               *string         `json:"formula"`
	SortOrder             *int            `json:"sort_order"`
	IsActive              *bool           `json:"is_active"`
}

func normalizeFieldEntity(entity string) string {
	if entity == "claim" {
		return "expense_claim"
	}
	return entity
}

func scanFieldDefinition(scanner interface{ Scan(...any) error }) (fieldDefinition, error) {
	var d fieldDefinition
	var optionsRaw, defaultRaw, rulesRaw, conditionRaw string
	var defaultNullable *string
	err := scanner.Scan(&d.ID, &d.Entity, &d.Name, &d.Label, &d.FieldType, &optionsRaw, &d.Required,
		&d.Section, &defaultNullable, &rulesRaw, &conditionRaw, &d.LookupEntity, &d.Formula, &d.SortOrder, &d.IsActive)
	if err != nil {
		return d, err
	}
	if json.Unmarshal([]byte(optionsRaw), &d.Options) != nil || json.Unmarshal([]byte(rulesRaw), &d.ValidationRules) != nil || json.Unmarshal([]byte(conditionRaw), &d.ConditionalVisibility) != nil {
		return d, fmt.Errorf("invalid stored field definition")
	}
	if defaultNullable != nil {
		defaultRaw = *defaultNullable
		if json.Unmarshal([]byte(defaultRaw), &d.DefaultValue) != nil {
			return d, fmt.Errorf("invalid stored default value")
		}
	}
	return d, nil
}

const fieldDefinitionSelect = `SELECT id,entity,name,label,field_type,options::text,required,section,
	default_value::text,validation_rules::text,conditional_visibility::text,COALESCE(lookup_entity,''),COALESCE(formula,''),sort_order,is_active FROM field_definitions`

// ListFieldDefinitions returns definitions for form rendering and administration.
func (h *Handler) ListFieldDefinitions(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	entity := normalizeFieldEntity(r.URL.Query().Get("entity"))
	if entity != "" && !validFieldEntities[entity] {
		services.Error(w, r, services.BadRequest("unsupported custom field entity"))
		return
	}
	rows, err := h.DB.Query(r.Context(), fieldDefinitionSelect+`
		WHERE workspace_id=client_workspace_id($1) AND ($2::text='' OR entity=$2)
		ORDER BY entity,section,sort_order,label`, p.OrgID, entity)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []fieldDefinition{}
	for rows.Next() {
		d, scanErr := scanFieldDefinition(rows)
		if scanErr != nil {
			services.Error(w, r, scanErr)
			return
		}
		out = append(out, d)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

func numberRule(rules map[string]any, key string) (float64, bool, bool) {
	value, exists := rules[key]
	if !exists {
		return 0, false, true
	}
	number, ok := value.(float64)
	return number, true, ok && !math.IsNaN(number) && !math.IsInf(number, 0)
}

func (h *Handler) validateFieldDefinition(r *http.Request, d *fieldDefinition, selfID *uuid.UUID) error {
	d.Entity = normalizeFieldEntity(strings.TrimSpace(d.Entity))
	d.Name = strings.ToLower(strings.TrimSpace(d.Name))
	d.Label = strings.TrimSpace(d.Label)
	d.Section = strings.TrimSpace(d.Section)
	d.LookupEntity = strings.TrimSpace(d.LookupEntity)
	d.Formula = strings.TrimSpace(d.Formula)
	if !validFieldEntities[d.Entity] {
		return services.BadRequest("unsupported custom field entity")
	}
	if !fieldNameRe.MatchString(d.Name) {
		return services.BadRequest("name must be snake_case (letters, digits, underscore)")
	}
	if d.Label == "" || len(d.Label) > 150 {
		return services.BadRequest("label must contain 1-150 characters")
	}
	if !validFieldTypes[d.FieldType] {
		return services.BadRequest("unsupported custom field type")
	}
	if d.Section == "" {
		d.Section = "Additional fields"
	}
	if len(d.Section) > 100 || d.SortOrder < 0 || d.SortOrder > 100000 {
		return services.BadRequest("invalid section or display order")
	}
	seen := map[string]bool{}
	for index := range d.Options {
		d.Options[index] = strings.TrimSpace(d.Options[index])
		if d.Options[index] == "" || len(d.Options[index]) > 200 || seen[d.Options[index]] {
			return services.BadRequest("options must be unique and contain 1-200 characters")
		}
		seen[d.Options[index]] = true
	}
	if (d.FieldType == "select" || d.FieldType == "multiselect") && len(d.Options) == 0 {
		return services.BadRequest("select and multiselect fields require options")
	}
	if d.FieldType != "select" && d.FieldType != "multiselect" && len(d.Options) > 0 {
		return services.BadRequest("options apply only to select and multiselect fields")
	}
	if d.FieldType == "lookup" && !validLookupEntities[d.LookupEntity] {
		return services.BadRequest("lookup_entity must be user, customer or product")
	}
	if d.FieldType != "lookup" && d.LookupEntity != "" {
		return services.BadRequest("lookup_entity applies only to lookup fields")
	}
	if d.FieldType == "formula" && d.Required {
		return services.BadRequest("read-only formula fields cannot be mandatory")
	}
	if d.FieldType != "formula" && d.Formula != "" {
		return services.BadRequest("formula applies only to formula fields")
	}
	if d.ValidationRules == nil {
		d.ValidationRules = map[string]any{}
	}
	if d.ConditionalVisibility == nil {
		d.ConditionalVisibility = map[string]any{}
	}
	for key := range d.ValidationRules {
		switch key {
		case "min", "max", "min_length", "max_length", "regex":
		default:
			return services.BadRequest("unknown validation rule: " + key)
		}
	}
	for _, key := range []string{"min", "max", "min_length", "max_length"} {
		if _, _, valid := numberRule(d.ValidationRules, key); !valid {
			return services.BadRequest(key + " must be a finite number")
		}
	}
	minimum, hasMin, _ := numberRule(d.ValidationRules, "min")
	maximum, hasMax, _ := numberRule(d.ValidationRules, "max")
	if hasMin && hasMax && minimum > maximum {
		return services.BadRequest("min cannot exceed max")
	}
	minLength, hasMinLength, _ := numberRule(d.ValidationRules, "min_length")
	maxLength, hasMaxLength, _ := numberRule(d.ValidationRules, "max_length")
	if (hasMinLength && (minLength < 0 || minLength != math.Trunc(minLength))) || (hasMaxLength && (maxLength < 0 || maxLength != math.Trunc(maxLength))) || (hasMinLength && hasMaxLength && minLength > maxLength) {
		return services.BadRequest("length rules must be non-negative integers in ascending order")
	}
	if regexValue, exists := d.ValidationRules["regex"]; exists {
		pattern, ok := regexValue.(string)
		if !ok || len(pattern) > 500 {
			return services.BadRequest("regex must be a string of at most 500 characters")
		}
		if _, err := regexp.Compile(pattern); err != nil {
			return services.BadRequest("validation regex is invalid")
		}
	}
	p, _ := services.FromContext(r.Context())
	if len(d.ConditionalVisibility) > 0 {
		for key := range d.ConditionalVisibility {
			if key != "field" && key != "operator" && key != "value" {
				return services.BadRequest("unknown conditional visibility property: " + key)
			}
		}
		field, fieldOK := d.ConditionalVisibility["field"].(string)
		operator := "equals"
		if raw, exists := d.ConditionalVisibility["operator"]; exists {
			operator, _ = raw.(string)
		}
		if !fieldOK || !fieldNameRe.MatchString(field) || field == d.Name || !validConditionOperators[operator] {
			return services.BadRequest("conditional visibility requires another valid field and supported operator")
		}
		var exists bool
		if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM field_definitions WHERE workspace_id=client_workspace_id($1) AND entity=$2 AND name=$3)`, p.OrgID, d.Entity, field).Scan(&exists); err != nil || !exists {
			return services.BadRequest("conditional visibility references an unknown field")
		}
	}
	if d.FieldType == "formula" {
		rows, err := h.DB.Query(r.Context(), `SELECT name FROM field_definitions WHERE workspace_id=client_workspace_id($1) AND entity=$2 AND field_type IN ('number','currency') AND ($3::uuid IS NULL OR id<>$3::uuid)`, p.OrgID, d.Entity, selfID)
		if err != nil {
			return err
		}
		numericFields := map[string]bool{}
		for rows.Next() {
			var name string
			if rows.Scan(&name) == nil {
				numericFields[name] = true
			}
		}
		rows.Close()
		if err := validateFormulaExpression(d.Formula, numericFields); err != nil {
			return services.BadRequest(err.Error())
		}
	}
	if err := validateFieldDefault(d); err != nil {
		return err
	}
	return nil
}

func validateFieldDefault(d *fieldDefinition) error {
	if d.DefaultValue == nil {
		return nil
	}
	invalid := func() error {
		return services.BadRequest("default value does not match " + d.Name + " field type or options")
	}
	switch d.FieldType {
	case "number", "currency":
		value, ok := d.DefaultValue.(float64)
		if !ok || math.IsNaN(value) || math.IsInf(value, 0) {
			return invalid()
		}
	case "text", "textarea", "url", "file":
		if _, ok := d.DefaultValue.(string); !ok {
			return invalid()
		}
	case "date":
		value, ok := d.DefaultValue.(string)
		if !ok {
			return invalid()
		}
		if _, err := time.Parse("2006-01-02", value); err != nil {
			return invalid()
		}
	case "time":
		value, ok := d.DefaultValue.(string)
		if !ok {
			return invalid()
		}
		valid := false
		for _, layout := range []string{"15:04", "15:04:05"} {
			if _, err := time.Parse(layout, value); err == nil {
				valid = true
			}
		}
		if !valid {
			return invalid()
		}
	case "datetime":
		value, ok := d.DefaultValue.(string)
		if !ok {
			return invalid()
		}
		valid := false
		for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05", time.RFC3339} {
			if _, err := time.Parse(layout, value); err == nil {
				valid = true
			}
		}
		if !valid {
			return invalid()
		}
	case "boolean":
		if _, ok := d.DefaultValue.(bool); !ok {
			return invalid()
		}
	case "select":
		value, ok := d.DefaultValue.(string)
		if !ok {
			return invalid()
		}
		found := false
		for _, option := range d.Options {
			if option == value {
				found = true
			}
		}
		if !found {
			return invalid()
		}
	case "multiselect":
		values, ok := d.DefaultValue.([]any)
		if !ok {
			return invalid()
		}
		for _, raw := range values {
			value, stringOK := raw.(string)
			if !stringOK {
				return invalid()
			}
			found := false
			for _, option := range d.Options {
				if option == value {
					found = true
				}
			}
			if !found {
				return invalid()
			}
		}
	case "lookup", "user":
		value, ok := d.DefaultValue.(string)
		if !ok {
			return invalid()
		}
		if _, err := uuid.Parse(value); err != nil {
			return invalid()
		}
	case "formula":
		return services.BadRequest("formula fields cannot have stored default values")
	}
	if d.FieldType == "url" {
		value := d.DefaultValue.(string)
		if !strings.HasPrefix(strings.ToLower(value), "http://") && !strings.HasPrefix(strings.ToLower(value), "https://") {
			return invalid()
		}
	}
	if d.FieldType == "file" {
		value := strings.ToLower(d.DefaultValue.(string))
		if !strings.HasPrefix(value, "https://") && !strings.HasPrefix(value, "http://") && !strings.HasPrefix(value, "s3://") && !strings.HasPrefix(value, "/api/") {
			return invalid()
		}
	}
	return nil
}

func nullableJSON(value any) any {
	if value == nil {
		return nil
	}
	raw, _ := json.Marshal(value)
	return string(raw)
}

func (h *Handler) CreateFieldDefinition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req fieldDefinitionRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	d := fieldDefinition{Entity: req.Entity, Name: req.Name, Label: req.Label, FieldType: req.FieldType, Options: req.Options,
		Required: req.Required, Section: req.Section, ValidationRules: req.ValidationRules, ConditionalVisibility: req.ConditionalVisibility,
		LookupEntity: req.LookupEntity, Formula: req.Formula, SortOrder: req.SortOrder, IsActive: true}
	if len(req.DefaultValue) > 0 && string(req.DefaultValue) != "null" {
		if json.Unmarshal(req.DefaultValue, &d.DefaultValue) != nil {
			services.Error(w, r, services.BadRequest("invalid default value"))
			return
		}
	}
	if err := h.validateFieldDefinition(r, &d, nil); err != nil {
		services.Error(w, r, err)
		return
	}
	rules, _ := json.Marshal(d.ValidationRules)
	condition, _ := json.Marshal(d.ConditionalVisibility)
	options, _ := json.Marshal(d.Options)
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `INSERT INTO field_definitions(workspace_id,org_id,entity,name,label,field_type,options,required,section,default_value,validation_rules,conditional_visibility,lookup_entity,formula,sort_order)
		SELECT client_workspace_id($1),$1,$2,$3,$4,$5,$6::jsonb,$7,$8,$9::jsonb,$10::jsonb,$11::jsonb,NULLIF($12,''),NULLIF($13,''),$14 RETURNING id`,
		p.OrgID, d.Entity, d.Name, d.Label, d.FieldType, string(options), d.Required, d.Section, nullableJSON(d.DefaultValue), string(rules), string(condition), d.LookupEntity, d.Formula, d.SortOrder).Scan(&id)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			services.Error(w, r, services.Conflict("a field with this name already exists for that entity"))
			return
		}
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "field_definition", id, "create", "", string(mustJSON(d)))
	services.JSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (h *Handler) PatchFieldDefinition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	d, err := scanFieldDefinition(h.DB.QueryRow(r.Context(), fieldDefinitionSelect+` WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID))
	if err != nil {
		services.Error(w, r, services.NotFound("field definition not found"))
		return
	}
	oldJSON := string(mustJSON(d))
	var req fieldDefinitionPatch
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Label != nil {
		d.Label = *req.Label
	}
	if req.Options != nil {
		d.Options = *req.Options
	}
	if req.Required != nil {
		d.Required = *req.Required
	}
	if req.Section != nil {
		d.Section = *req.Section
	}
	if req.ValidationRules != nil {
		d.ValidationRules = req.ValidationRules
	}
	if req.ConditionalVisibility != nil {
		d.ConditionalVisibility = req.ConditionalVisibility
	}
	if req.LookupEntity != nil {
		d.LookupEntity = *req.LookupEntity
	}
	if req.Formula != nil {
		d.Formula = *req.Formula
	}
	if req.SortOrder != nil {
		d.SortOrder = *req.SortOrder
	}
	if req.IsActive != nil {
		d.IsActive = *req.IsActive
	}
	if req.DefaultValue != nil {
		d.DefaultValue = nil
		if string(req.DefaultValue) != "null" {
			if json.Unmarshal(req.DefaultValue, &d.DefaultValue) != nil {
				services.Error(w, r, services.BadRequest("invalid default value"))
				return
			}
		}
	}
	if err := h.validateFieldDefinition(r, &d, &d.ID); err != nil {
		services.Error(w, r, err)
		return
	}
	rules, _ := json.Marshal(d.ValidationRules)
	condition, _ := json.Marshal(d.ConditionalVisibility)
	options, _ := json.Marshal(d.Options)
	tag, err := h.DB.Exec(r.Context(), `UPDATE field_definitions SET label=$3,options=$4::jsonb,required=$5,section=$6,default_value=$7::jsonb,
		validation_rules=$8::jsonb,conditional_visibility=$9::jsonb,lookup_entity=NULLIF($10,''),formula=NULLIF($11,''),sort_order=$12,is_active=$13,updated_at=now()
		WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID, d.Label, string(options), d.Required, d.Section, nullableJSON(d.DefaultValue), string(rules), string(condition), d.LookupEntity, d.Formula, d.SortOrder, d.IsActive)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("field definition not found"))
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "field_definition", d.ID, "update", oldJSON, string(mustJSON(d)))
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func mustJSON(value any) []byte { raw, _ := json.Marshal(value); return raw }

func (h *Handler) DeleteFieldDefinition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	old, err := scanFieldDefinition(h.DB.QueryRow(r.Context(), fieldDefinitionSelect+` WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID))
	if err != nil {
		services.Error(w, r, services.NotFound("field definition not found"))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM field_definitions WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("field definition not found"))
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "field_definition", old.ID, "delete", string(mustJSON(old)), "")
	services.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
