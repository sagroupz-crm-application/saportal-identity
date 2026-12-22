// Package handler — crm_picklists.go: dynamic workspace-scoped CRM dropdown
// masters and unified runtime CRM policy + user capability endpoint.
package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"identity/services"
)

type PicklistCategoryMeta struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

var crmPicklistCategories = []PicklistCategoryMeta{
	{Key: "group", Label: "Business Groups", Description: "Company/group classification on Leads & Enquiries (e.g. Spark, SA Groupz)."},
	{Key: "lead_source", Label: "Lead & Enquiry Sources", Description: "Origin of incoming leads and enquiries (e.g. Sales Person, Direct Company, Manufacturer, SA Tender team)."},
	{Key: "mode", Label: "Communication Modes", Description: "Channel through which lead/enquiry arrived (e.g. Mail, Whatsapp, Oral, GEM)."},
	{Key: "customer_type", Label: "Customer Types", Description: "Customer classification including OEM, End User, EPC, Distributor, Dealer."},
	{Key: "department", Label: "Customer Departments", Description: "Customer contact departments (e.g. Purchase, Maintenance, Projects, Instrumentation)."},
	{Key: "salutation", Label: "Contact Salutations", Description: "Name prefixes for contacts (Mr., Mrs., Ms., Dr., Er., M/s.)."},
	{Key: "country_code", Label: "Phone Country Codes", Description: "International dialing codes for contact numbers (+91, +971, +1, etc.)."},
	{Key: "lead_status", Label: "Lead Statuses", Description: "Lifecycle statuses for Leads (mark loss or qualified flags in metadata)."},
	{Key: "lead_rating", Label: "Lead Ratings", Description: "Warmth ratings for Leads (Hot, Warm, Cold)."},
	{Key: "lead_activity_kind", Label: "Lead Activity Types", Description: "Outreach & follow-up activity categories on Leads."},
	{Key: "offer_status", Label: "Offer Statuses (CSG)", Description: "Enquiry/Offer progress statuses (Pending with CSG, Pending with Vendor, Quoted, etc.)."},
	{Key: "order_status", Label: "Order Statuses (Sales)", Description: "Sales forecast & outcome statuses (Live, Budget, Won, Lost, Regret, Closed, Differ, Hold)."},
	{Key: "expected_month", Label: "Order Expected Months", Description: "Expected & revised order closing month options (Jan–Dec, Differ)."},
	{Key: "loss_reason", Label: "Reasons for Loss / Regret", Description: "Standardized reasons when a Lead or Enquiry is Lost, Unqualified or Regret."},
	{Key: "sub_brand", Label: "Product Sub-Brands", Description: "Sub-brand catalog options linked optionally to a parent Brand in meta.brand."},
	{Key: "uom", Label: "Units of Measure (UOM)", Description: "Product & Kit component units (NOS, SET, LOT, MTR, KLD, etc.)."},
	{Key: "tax_slab", Label: "GST / Tax Slabs (%)", Description: "Selectable tax percentage slabs on Product Master items."},
	{Key: "location_type", Label: "Customer Location Types", Description: "Address & site categories on Customer Master (Main Office, Branch, Site, Billing, Shipping)."},
	{Key: "quotation_status", Label: "Quotation Statuses", Description: "Lifecycle statuses for Quotations / Offers."},
	{Key: "payment_terms", Label: "Customer Payment Terms", Description: "Zoho Books-style commercial payment terms on Customers."},
	{Key: "order_expected", Label: "Order Expected Confidence", Description: "Sales confidence options on Enquiries (e.g. Yes, 50-50, No)."},
	{Key: "sales_order_status", Label: "Sales Order Statuses", Description: "Fulfillment lifecycle statuses for Sales Orders (draft, confirmed, dispatched, completed, cancelled)."},
	{Key: "payment_method", Label: "Order Payment Methods", Description: "Collection modes on Sales Orders (cash, bank_transfer, upi, card, cheque, other)."},
}

type PicklistItemDTO struct {
	ID        uuid.UUID      `json:"id"`
	Category  string         `json:"category"`
	Code      string         `json:"code"`
	Label     string         `json:"label"`
	SortOrder int            `json:"sort_order"`
	IsDefault bool           `json:"is_default"`
	IsActive  bool           `json:"is_active"`
	Meta      map[string]any `json:"meta"`
	UpdatedAt time.Time      `json:"updated_at"`
}

func validPicklistCategory(cat string) bool {
	return cat != "" && utf8.RuneCountInString(cat) <= 64
}

// ListCRMPicklists returns active (or all, when include_inactive=true) picklist
// options for the caller's workspace grouped by category.
func (h *Handler) ListCRMPicklists(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	category := strings.TrimSpace(r.URL.Query().Get("category"))
	includeInactive := r.URL.Query().Get("include_inactive") == "true"

	rows, err := h.DB.Query(r.Context(), `
		SELECT id, category, code, label, sort_order, is_default, is_active, COALESCE(meta, '{}'::jsonb)::text, updated_at
		FROM crm_picklists
		WHERE workspace_id = client_workspace_id($1)
		  AND ($2 = '' OR category = $2)
		  AND ($3 OR is_active)
		ORDER BY category, sort_order, label`, p.OrgID, category, includeInactive)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()

	items := []PicklistItemDTO{}
	grouped := map[string][]PicklistItemDTO{}
	for rows.Next() {
		var it PicklistItemDTO
		var metaRaw string
		if err := rows.Scan(&it.ID, &it.Category, &it.Code, &it.Label, &it.SortOrder, &it.IsDefault, &it.IsActive, &metaRaw, &it.UpdatedAt); err != nil {
			services.Error(w, r, err)
			return
		}
		it.Meta = map[string]any{}
		_ = json.Unmarshal([]byte(metaRaw), &it.Meta)
		items = append(items, it)
		grouped[it.Category] = append(grouped[it.Category], it)
	}
	if err := rows.Err(); err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{
		"data":       items,
		"grouped":    grouped,
		"categories": crmPicklistCategories,
	})
}

type picklistWriteRequest struct {
	Category  string         `json:"category"`
	Code      string         `json:"code"`
	Label     string         `json:"label"`
	SortOrder *int           `json:"sort_order"`
	IsDefault *bool          `json:"is_default"`
	IsActive  *bool          `json:"is_active"`
	Meta      map[string]any `json:"meta"`
}

// CreateCRMPicklist adds a new configurable option to any CRM picklist category.
func (h *Handler) CreateCRMPicklist(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req picklistWriteRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	req.Category = strings.TrimSpace(req.Category)
	req.Label = strings.TrimSpace(req.Label)
	req.Code = strings.TrimSpace(req.Code)
	if req.Code == "" {
		req.Code = req.Label
	}
	if !validPicklistCategory(req.Category) || req.Label == "" || utf8.RuneCountInString(req.Label) > 160 || utf8.RuneCountInString(req.Code) > 160 {
		services.Error(w, r, services.BadRequest("category, code and label (1-160 chars) are required"))
		return
	}
	sortOrder := 100
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}
	isDefault := req.IsDefault != nil && *req.IsDefault
	isActive := req.IsActive == nil || *req.IsActive
	if req.Meta == nil {
		req.Meta = map[string]any{}
	}
	metaRaw, _ := json.Marshal(req.Meta)

	var id uuid.UUID
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if isDefault {
			if _, err := tx.Exec(r.Context(), `UPDATE crm_picklists SET is_default = false, updated_at = now()
				WHERE workspace_id = client_workspace_id($1) AND category = $2 AND is_default`, p.OrgID, req.Category); err != nil {
				return err
			}
		}
		return tx.QueryRow(r.Context(), `
			INSERT INTO crm_picklists (workspace_id, category, code, label, sort_order, is_default, is_active, meta)
			VALUES (client_workspace_id($1), $2, $3, $4, $5, $6, $7, $8::jsonb)
			RETURNING id`,
			p.OrgID, req.Category, req.Code, req.Label, sortOrder, isDefault, isActive, string(metaRaw)).Scan(&id)
	})
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") || strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			services.Error(w, r, services.Conflict("an option with this code already exists in "+req.Category))
			return
		}
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "crm_picklist", id, "create", "", req.Category+":"+req.Code)
	services.JSON(w, http.StatusCreated, map[string]any{"id": id, "status": "created"})
}

// UpdateCRMPicklist updates label, sort order, default/active status, or metadata.
func (h *Handler) UpdateCRMPicklist(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid picklist item id"))
		return
	}
	var req picklistWriteRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	var category, code, label string
	var sortOrder int
	var isDefault, isActive bool
	var metaRaw string
	err = h.DB.QueryRow(r.Context(), `
		SELECT category, code, label, sort_order, is_default, is_active, COALESCE(meta,'{}'::jsonb)::text
		FROM crm_picklists WHERE id = $1 AND workspace_id = client_workspace_id($2)`, id, p.OrgID).
		Scan(&category, &code, &label, &sortOrder, &isDefault, &isActive, &metaRaw)
	if err != nil {
		services.Error(w, r, services.NotFound("picklist option not found"))
		return
	}
	if strings.TrimSpace(req.Label) != "" {
		label = strings.TrimSpace(req.Label)
	}
	if strings.TrimSpace(req.Code) != "" {
		code = strings.TrimSpace(req.Code)
	}
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}
	if req.IsDefault != nil {
		isDefault = *req.IsDefault
	}
	if req.IsActive != nil {
		isActive = *req.IsActive
	}
	if req.Meta != nil {
		b, _ := json.Marshal(req.Meta)
		metaRaw = string(b)
	}
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if isDefault {
			if _, err := tx.Exec(r.Context(), `UPDATE crm_picklists SET is_default = false, updated_at = now()
				WHERE workspace_id = client_workspace_id($1) AND category = $2 AND id <> $3 AND is_default`,
				p.OrgID, category, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(r.Context(), `
			UPDATE crm_picklists
			SET code = $3, label = $4, sort_order = $5, is_default = $6, is_active = $7, meta = $8::jsonb, updated_at = now()
			WHERE id = $1 AND workspace_id = client_workspace_id($2)`,
			id, p.OrgID, code, label, sortOrder, isDefault, isActive, metaRaw)
		return err
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "crm_picklist", id, "update", "", category+":"+code)
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

// DeleteCRMPicklist removes a non-system option from a CRM picklist category.
func (h *Handler) DeleteCRMPicklist(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid picklist item id"))
		return
	}
	var isSystem bool
	_ = h.DB.QueryRow(r.Context(), `SELECT COALESCE((meta->>'is_system')::boolean, false)
		FROM crm_picklists WHERE id = $1 AND workspace_id = client_workspace_id($2)`, id, p.OrgID).Scan(&isSystem)
	if isSystem {
		services.Error(w, r, services.Conflict("system lifecycle options cannot be deleted; rename or reorder them instead"))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM crm_picklists WHERE id = $1 AND workspace_id = client_workspace_id($2)`, id, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("picklist option not found"))
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "crm_picklist", id, "delete", "", "")
	services.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// GetCRMConfig returns the caller's live role-resolved CRM permissions, data scopes,
// active picklists, and organization CRM/Quotation/Stock policies in one round-trip
// so frontend screens never rely on hardcoded role names or static dropdowns.
func (h *Handler) GetCRMConfig(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())

	var roleID *uuid.UUID
	var roleName, baseRole, oppScope string
	_ = h.DB.QueryRow(r.Context(), `
		SELECT u.role_id,
		       COALESCE(NULLIF(ro.name,''), initcap(replace(u.role::text,'_',' '))),
		       COALESCE(ro.base_role::text, u.role::text),
		       resolve_user_data_scope(u.id, 'opportunities')
		FROM users u
		LEFT JOIN roles ro ON ro.id = u.role_id
		WHERE u.id = $1`, p.UserID).Scan(&roleID, &roleName, &baseRole, &oppScope)

	modules := []string{"leads", "opportunities", "quotations", "customers", "products", "orders", "settings", "stages"}
	actions := []string{"view", "create", "edit", "delete", "approve", "export"}
	perms := map[string]bool{}
	for _, m := range modules {
		for _, a := range actions {
			key := m + "." + a
			var ok bool
			_ = h.DB.QueryRow(r.Context(), `SELECT user_has_permission($1, $2)`, p.UserID, key).Scan(&ok)
			perms[key] = ok
		}
	}
	perms["quotations.change_status"] = perms["quotations.create"] || perms["quotations.edit"] || perms["quotations.approve"]

	policies := map[string]json.RawMessage{
		"crm_sales_policy":     defaultSettings["crm_sales_policy"],
		"quotation_policy":     defaultSettings["quotation_policy"],
		"product_stock_policy": defaultSettings["product_stock_policy"],
		"approval_matrix":      defaultSettings["approval_matrix"],
		"discount_tiers":       defaultSettings["discount_tiers"],
		"opportunity_defaults": defaultSettings["opportunity_defaults"],
	}
	sRows, err := h.DB.Query(r.Context(), `
		SELECT os.key, os.value::text
		FROM org_settings os
		JOIN organizations o ON o.id = os.org_id
		WHERE o.workspace_id = client_workspace_id($1)
		  AND (os.org_id = $1 OR o.is_workspace_root)
		  AND os.key IN ('crm_sales_policy','quotation_policy','product_stock_policy','approval_matrix','discount_tiers','opportunity_defaults')
		ORDER BY (os.org_id = $1) ASC`,
		p.OrgID)
	if err == nil {
		for sRows.Next() {
			var k, v string
			if sRows.Scan(&k, &v) == nil {
				policies[k] = json.RawMessage(v)
			}
		}
		sRows.Close()
	}

	grouped := map[string][]PicklistItemDTO{}
	pRows, err := h.DB.Query(r.Context(), `
		SELECT id, category, code, label, sort_order, is_default, is_active, COALESCE(meta,'{}'::jsonb)::text, updated_at
		FROM crm_picklists
		WHERE workspace_id = client_workspace_id($1) AND is_active
		ORDER BY category, sort_order, label`, p.OrgID)
	if err == nil {
		for pRows.Next() {
			var it PicklistItemDTO
			var metaRaw string
			if pRows.Scan(&it.ID, &it.Category, &it.Code, &it.Label, &it.SortOrder, &it.IsDefault, &it.IsActive, &metaRaw, &it.UpdatedAt) == nil {
				it.Meta = map[string]any{}
				_ = json.Unmarshal([]byte(metaRaw), &it.Meta)
				grouped[it.Category] = append(grouped[it.Category], it)
			}
		}
		pRows.Close()
	}

	// Evaluate CSG vs Sales column editability dynamically against crm_sales_policy
	canEditCSG := perms["opportunities.edit"]
	canEditSales := perms["opportunities.edit"]
	if p.Role != services.RoleSuperAdmin {
		var crmPol struct {
			CSGEditableRoles   []string `json:"csg_editable_roles"`
			SalesEditableRoles []string `json:"sales_editable_roles"`
		}
		if json.Unmarshal(policies["crm_sales_policy"], &crmPol) == nil {
			roleMatches := func(allowed []string) bool {
				if len(allowed) == 0 {
					return true
				}
				for _, candidate := range allowed {
					c := strings.TrimSpace(candidate)
					if strings.EqualFold(c, roleName) || strings.EqualFold(c, baseRole) || (roleID != nil && strings.EqualFold(c, roleID.String())) {
						return true
					}
				}
				return false
			}
			if !roleMatches(crmPol.CSGEditableRoles) {
				canEditCSG = false
			}
			if !roleMatches(crmPol.SalesEditableRoles) {
				canEditSales = false
			}
		}
	}

	services.JSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{
			"role_id":        roleID,
			"role_name":      roleName,
			"base_role":      baseRole,
			"data_scope":     oppScope,
			"permissions":    perms,
			"can_edit_csg":   canEditCSG,
			"can_edit_sales": canEditSales,
			"policies":       policies,
			"picklists":      grouped,
		},
	})
}
