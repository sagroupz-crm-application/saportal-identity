// Package handler — organizations.go: organization management + expense rates.
package handler

import (
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"identity/services"
)

// ListOrganizations returns internal divisions and/or external customers in
// the caller's workspace. kind=internal powers user assignment and team
// reporting; kind=customer powers Sales and Operations customer pickers.
func (h *Handler) ListOrganizations(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	if kind != "" && kind != "internal" && kind != "customer" {
		services.Error(w, r, services.BadRequest("kind must be internal or customer"))
		return
	}
	if kind != "customer" {
		allowed, err := h.DB.HasPermission(r.Context(), p, "internal_divisions.view")
		if err != nil {
			services.Error(w, r, err)
			return
		}
		if !allowed {
			services.Error(w, r, services.Forbidden("missing permission: internal_divisions.view"))
			return
		}
	}
	rows, err := h.DB.Query(r.Context(),
		`SELECT o.id, o.name, o.parent_id, o.logo_url, o.settings, o.status, o.kind, o.is_workspace_root, o.created_at, o.custom_fields,
		        (SELECT count(*) FROM customer_contacts cc WHERE cc.customer_org_id = o.id AND cc.is_active),
		        (SELECT count(*) FROM customer_locations cl WHERE cl.customer_org_id = o.id AND cl.is_active)
		 FROM organizations o
		 WHERE o.workspace_id = client_workspace_id($1) AND ($2 = '' OR o.kind = $2)
		 ORDER BY o.name`, p.OrgID, kind)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id uuid.UUID
		var parentID *uuid.UUID
		var name, status, orgKind string
		var isRoot bool
		var logo *string
		var settings map[string]any
		var customFields map[string]any
		var createdAt time.Time
		var contactCount, locationCount int
		if err := rows.Scan(&id, &name, &parentID, &logo, &settings, &status, &orgKind, &isRoot, &createdAt, &customFields, &contactCount, &locationCount); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": id, "name": name, "parent_id": parentID, "logo_url": logo,
			"settings": settings, "status": status, "kind": orgKind, "is_workspace_root": isRoot,
			"created_at": createdAt, "custom_fields": customFields,
			"contact_count": contactCount, "location_count": locationCount})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *Handler) canManageOrganizationKind(r *http.Request, p services.Principal, kind, action string) (bool, string, error) {
	if kind == "internal" {
		perm := "internal_divisions." + action
		ok, err := h.DB.HasPermission(r.Context(), p, perm)
		return ok, perm, err
	}
	perm := "customers." + action
	var ok bool
	if err := h.DB.QueryRow(r.Context(), `SELECT user_has_permission($1, $2)`, p.UserID, perm).Scan(&ok); err == nil {
		return ok, perm, nil
	}
	ok, err := h.DB.HasPermission(r.Context(), p, perm)
	return ok, perm, err
}

// CreateOrganization creates an external customer by default. Passing
// kind=internal creates a division under the workspace's internal root.
func (h *Handler) CreateOrganization(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		Name         string         `json:"name"`
		Kind         string         `json:"kind"`
		ParentID     *string        `json:"parent_id"`
		LogoURL      *string        `json:"logo_url"`
		Settings     map[string]any `json:"settings"`
		CustomFields map[string]any `json:"custom_fields"`
		Status       string         `json:"status"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		services.Error(w, r, services.BadRequest("name is required"))
		return
	}
	if req.Kind == "" {
		req.Kind = "customer"
	}
	if req.Kind != "internal" && req.Kind != "customer" {
		services.Error(w, r, services.BadRequest("kind must be internal or customer"))
		return
	}
	if ok, perm, err := h.canManageOrganizationKind(r, p, req.Kind, "create"); err != nil {
		services.Error(w, r, err)
		return
	} else if !ok {
		services.Error(w, r, services.Forbidden("missing permission: "+perm))
		return
	}
	if req.Status == "" {
		req.Status = "active"
	}
	if req.Status != "active" && req.Status != "inactive" {
		services.Error(w, r, services.BadRequest("status must be active or inactive"))
		return
	}
	if req.ParentID != nil && strings.TrimSpace(*req.ParentID) != "" {
		if _, err := uuid.Parse(strings.TrimSpace(*req.ParentID)); err != nil {
			services.Error(w, r, services.BadRequest("parent_id must be a valid organization ID"))
			return
		}
		var validParent bool
		if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(
			SELECT 1 FROM organizations parent
			WHERE parent.id = $1::uuid AND parent.workspace_id = client_workspace_id($2) AND parent.kind = $3
		)`, *req.ParentID, p.OrgID, req.Kind).Scan(&validParent); err != nil || !validParent {
			services.Error(w, r, services.BadRequest("parent must be in the same workspace and organization kind"))
			return
		}
	}
	if req.Settings == nil {
		req.Settings = map[string]any{}
	}
	var id uuid.UUID
	var parentID *uuid.UUID
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if req.Kind == "customer" {
			if code, _ := req.Settings["customer_code"].(string); strings.TrimSpace(code) == "" {
				var allocated *string
				if allocErr := tx.QueryRow(r.Context(), `SELECT allocate_number_series($1,'customer','{}'::jsonb)`, p.OrgID).Scan(&allocated); allocErr == nil && allocated != nil && *allocated != "" {
					req.Settings["customer_code"] = *allocated
				}
			}
		}
		if err := tx.QueryRow(r.Context(),
			`INSERT INTO organizations (workspace_id, name, kind, parent_id, logo_url, settings, status, custom_fields)
			 SELECT client_workspace_id($1),$2,$6,NULLIF($3,'')::uuid,$4,COALESCE($5,'{}'::jsonb),$7,COALESCE($8,'{}'::jsonb)
			 WHERE NULLIF($3,'') IS NULL OR EXISTS (
			     SELECT 1 FROM organizations parent
			     WHERE parent.id = NULLIF($3,'')::uuid
			       AND parent.workspace_id = client_workspace_id($1)
			       AND parent.kind = $6
			 ) RETURNING id, parent_id`,
			p.OrgID, req.Name, req.ParentID, req.LogoURL, req.Settings, req.Kind, req.Status, req.CustomFields).Scan(&id, &parentID); err != nil {
			return err
		}
		if req.Kind == "customer" {
			contactName, _ := req.Settings["contact_person"].(string)
			contactName = strings.TrimSpace(contactName)
			if contactName != "" {
				salutation, _ := req.Settings["salutation"].(string)
				department, _ := req.Settings["department"].(string)
				countryCode, _ := req.Settings["country_code"].(string)
				if strings.TrimSpace(countryCode) == "" {
					countryCode = "+91"
				}
				phone, _ := req.Settings["phone"].(string)
				email, _ := req.Settings["email"].(string)
				_, _ = tx.Exec(r.Context(), `
					INSERT INTO customer_contacts (workspace_id, customer_org_id, salutation, name, department, country_code, phone, email, is_primary, is_active, created_by)
					VALUES (client_workspace_id($1), $2, NULLIF($3,''), $4, NULLIF($5,''), $6, NULLIF($7,''), NULLIF($8,''), true, true, $9)`,
					p.OrgID, id, strings.TrimSpace(salutation), contactName, strings.TrimSpace(department),
					strings.TrimSpace(countryCode), strings.TrimSpace(phone), strings.TrimSpace(email), p.UserID)
			}
		}
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusCreated, map[string]any{"id": id, "kind": req.Kind, "parent_id": parentID, "settings": req.Settings})
}

// UpdateOrganization edits a customer or internal division without allowing
// its kind to change. Workspace roots cannot be moved into another tree.
func (h *Handler) UpdateOrganization(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var req struct {
		Name         *string        `json:"name"`
		ParentID     *string        `json:"parent_id"` // customer: "" makes it a root
		LogoURL      *string        `json:"logo_url"`
		Settings     map[string]any `json:"settings"`
		CustomFields map[string]any `json:"custom_fields"`
		Status       *string        `json:"status"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Status != nil && *req.Status != "active" && *req.Status != "inactive" {
		services.Error(w, r, services.BadRequest("status must be active or inactive"))
		return
	}
	var kind string
	var isRoot bool
	if err := h.DB.QueryRow(r.Context(), `SELECT kind, is_workspace_root FROM organizations
		WHERE id=$1::uuid AND workspace_id=client_workspace_id($2)`, id, p.OrgID).Scan(&kind, &isRoot); err != nil {
		services.Error(w, r, services.NotFound("organization not found"))
		return
	}
	if ok, perm, err := h.canManageOrganizationKind(r, p, kind, "edit"); err != nil {
		services.Error(w, r, err)
		return
	} else if !ok {
		services.Error(w, r, services.Forbidden("missing permission: "+perm))
		return
	}
	if isRoot && req.ParentID != nil {
		services.Error(w, r, services.BadRequest("the workspace root cannot be moved"))
		return
	}
	if kind == "internal" && req.ParentID != nil && *req.ParentID == "" {
		services.Error(w, r, services.BadRequest("an internal division must have a parent division"))
		return
	}
	if req.ParentID != nil && *req.ParentID != "" {
		var cycle, validParent bool
		if err := h.DB.QueryRow(r.Context(),
			`SELECT org_in_subtree($1::uuid, $2::uuid), EXISTS(
				SELECT 1 FROM organizations parent WHERE parent.id=$1::uuid
				AND parent.workspace_id=client_workspace_id($3) AND parent.kind=$4
			)`, *req.ParentID, id, p.OrgID, kind).Scan(&cycle, &validParent); err != nil {
			services.Error(w, r, err)
			return
		}
		if cycle {
			services.Error(w, r, services.BadRequest("parent_id would create a cycle in the organization tree"))
			return
		}
		if !validParent {
			services.Error(w, r, services.BadRequest("parent must be in the same workspace and organization kind"))
			return
		}
	}
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE organizations SET
		  name = COALESCE(NULLIF($2,''), name),
		  parent_id = CASE WHEN $6::text IS NULL THEN parent_id WHEN $6 = '' THEN NULL ELSE $6::uuid END,
		  logo_url = COALESCE($3, logo_url),
		  settings = COALESCE($4, settings),
		  custom_fields = COALESCE($8, custom_fields),
		  status = COALESCE($5, status)
		WHERE id = $1::uuid AND workspace_id = client_workspace_id($7)`,
		id, req.Name, req.LogoURL, req.Settings, req.Status, req.ParentID, p.OrgID, req.CustomFields)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("organization not found"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated", "kind": kind})
}

// ListRates returns effective-dated per-vehicle reimbursement history.
func (h *Handler) ListRates(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `
		SELECT id, vehicle::text, rate_per_km, km_cap_daily, effective_from, is_active
		FROM expense_rates WHERE org_id = $1 ORDER BY vehicle, effective_from DESC, id DESC`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id uuid.UUID
		var v string
		var rate, cap float64
		var from time.Time
		var active bool
		if err := rows.Scan(&id, &v, &rate, &cap, &from, &active); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": id, "vehicle": v, "rate_per_km": rate, "km_cap_daily": cap, "effective_from": from, "is_active": active})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

type rateRequest struct {
	Vehicle       string   `json:"vehicle"`
	RatePerKm     *float64 `json:"rate_per_km"`
	KmCapDaily    *float64 `json:"km_cap_daily"`
	EffectiveFrom string   `json:"effective_from"`
	IsActive      *bool    `json:"is_active"`
}

func validRate(req rateRequest) string {
	if req.Vehicle != "two_wheeler" && req.Vehicle != "car" {
		return "vehicle must be two_wheeler|car"
	}
	if req.RatePerKm != nil && *req.RatePerKm < 0 {
		return "rate must be zero or greater"
	}
	if req.KmCapDaily != nil && *req.KmCapDaily <= 0 {
		return "daily km cap must be greater than zero"
	}
	return ""
}

// SetRate configures an effective-dated per-km rate and daily km cap.
func (h *Handler) SetRate(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req rateRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if msg := validRate(req); msg != "" || req.RatePerKm == nil {
		if msg == "" {
			msg = "rate_per_km is required"
		}
		services.Error(w, r, services.BadRequest(msg))
		return
	}
	capKm := 200.0
	if req.KmCapDaily != nil {
		capKm = *req.KmCapDaily
	}
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `
		INSERT INTO expense_rates (org_id, vehicle, rate_per_km, km_cap_daily, effective_from)
		VALUES ($1,$2,$3,$4,COALESCE(NULLIF($5,'')::date,CURRENT_DATE))
		ON CONFLICT (org_id, vehicle, effective_from)
		DO UPDATE SET rate_per_km=EXCLUDED.rate_per_km,km_cap_daily=EXCLUDED.km_cap_daily,updated_at=now()
		RETURNING id`, p.OrgID, req.Vehicle, *req.RatePerKm, capKm, req.EffectiveFrom).Scan(&id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "expense_rate", id, "save", "", "")
	services.JSON(w, http.StatusOK, map[string]any{"status": "saved", "id": id})
}

func (h *Handler) UpdateRate(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var req rateRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	var current rateRequest
	if err := h.DB.QueryRow(r.Context(), `SELECT vehicle::text,rate_per_km,km_cap_daily,effective_from::text,is_active FROM expense_rates WHERE id=$1 AND org_id=$2`, id, p.OrgID).Scan(&current.Vehicle, &current.RatePerKm, &current.KmCapDaily, &current.EffectiveFrom, &current.IsActive); err != nil {
		services.Error(w, r, services.NotFound("expense rate not found"))
		return
	}
	if req.Vehicle != "" {
		current.Vehicle = req.Vehicle
	}
	if req.RatePerKm != nil {
		current.RatePerKm = req.RatePerKm
	}
	if req.KmCapDaily != nil {
		current.KmCapDaily = req.KmCapDaily
	}
	if req.EffectiveFrom != "" {
		current.EffectiveFrom = req.EffectiveFrom
	}
	if msg := validRate(current); msg != "" {
		services.Error(w, r, services.BadRequest(msg))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `UPDATE expense_rates SET vehicle=$3::vehicle_type,rate_per_km=$4,km_cap_daily=$5,
		effective_from=$6::date,is_active=COALESCE($7,is_active),updated_at=now() WHERE id=$1 AND org_id=$2`, id, p.OrgID, current.Vehicle, current.RatePerKm, current.KmCapDaily, current.EffectiveFrom, req.IsActive)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("expense rate not found"))
		return
	}
	if uid, e := uuid.Parse(id); e == nil {
		h.DB.Audit(r.Context(), p.OrgID, p.UserID, "expense_rate", uid, "update", "", "")
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (h *Handler) DeleteRate(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM expense_rates WHERE id=$1 AND org_id=$2`, id, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("expense rate not found"))
		return
	}
	if uid, e := uuid.Parse(id); e == nil {
		h.DB.Audit(r.Context(), p.OrgID, p.UserID, "expense_rate", uid, "delete", "", "")
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
