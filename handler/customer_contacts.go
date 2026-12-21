// Package handler — customer_contacts.go: Zoho Books-style multi-contact
// directory for Customer Master records (organizations kind='customer').
package handler

import (
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"

	"identity/services"
)

type customerContactDTO struct {
	ID            uuid.UUID `json:"id"`
	CustomerOrgID uuid.UUID `json:"customer_org_id"`
	Salutation    *string   `json:"salutation,omitempty"`
	Name          string    `json:"name"`
	Department    *string   `json:"department,omitempty"`
	Designation   *string   `json:"designation,omitempty"`
	CountryCode   string    `json:"country_code"`
	Phone         *string   `json:"phone,omitempty"`
	Email         *string   `json:"email,omitempty"`
	OtherInfo     *string   `json:"other_info,omitempty"`
	IsPrimary     bool      `json:"is_primary"`
	IsActive      bool      `json:"is_active"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type customerContactRequest struct {
	Salutation  *string `json:"salutation"`
	Name        *string `json:"name"`
	Department  *string `json:"department"`
	Designation *string `json:"designation"`
	CountryCode *string `json:"country_code"`
	Phone       *string `json:"phone"`
	Email       *string `json:"email"`
	OtherInfo   *string `json:"other_info"`
	IsPrimary   *bool   `json:"is_primary"`
	IsActive    *bool   `json:"is_active"`
}

const customerContactColumns = `id, customer_org_id, salutation, name, department, designation,
	COALESCE(NULLIF(country_code,''), '+91'), phone, email, other_info, is_primary, is_active, created_at, updated_at`

func scanCustomerContact(row scanner) (customerContactDTO, error) {
	var c customerContactDTO
	err := row.Scan(&c.ID, &c.CustomerOrgID, &c.Salutation, &c.Name, &c.Department, &c.Designation,
		&c.CountryCode, &c.Phone, &c.Email, &c.OtherInfo, &c.IsPrimary, &c.IsActive, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

func validContactEmail(value *string) bool {
	if value == nil || strings.TrimSpace(*value) == "" {
		return true
	}
	addr, err := mail.ParseAddress(strings.TrimSpace(*value))
	return err == nil && addr.Address == strings.TrimSpace(*value)
}

func syncPrimaryContactToCustomerSettings(r *http.Request, tx services.Querier, customerID uuid.UUID, orgID uuid.UUID) {
	var salutation, phone, email *string
	var name, countryCode string
	err := tx.QueryRow(r.Context(), `
		SELECT salutation, name, COALESCE(NULLIF(country_code,''), '+91'), phone, email
		FROM customer_contacts
		WHERE customer_org_id = $1 AND workspace_id = client_workspace_id($2) AND is_active
		ORDER BY is_primary DESC, created_at
		LIMIT 1`, customerID, orgID).Scan(&salutation, &name, &countryCode, &phone, &email)
	if err != nil {
		return
	}
	fullName := strings.TrimSpace(name)
	if salutation != nil && strings.TrimSpace(*salutation) != "" {
		fullName = strings.TrimSpace(*salutation) + " " + fullName
	}
	fullPhone := ""
	if phone != nil && strings.TrimSpace(*phone) != "" {
		p := strings.TrimSpace(*phone)
		if strings.HasPrefix(p, "+") {
			fullPhone = p
		} else {
			fullPhone = strings.TrimSpace(countryCode) + " " + p
		}
	}
	emailStr := ""
	if email != nil {
		emailStr = strings.TrimSpace(*email)
	}
	_, _ = tx.Exec(r.Context(), `
		UPDATE organizations
		SET settings = COALESCE(settings, '{}'::jsonb) || jsonb_build_object(
			'contact_person', $3::text,
			'phone', $4::text,
			'email', $5::text
		)
		WHERE id = $1 AND workspace_id = client_workspace_id($2) AND kind = 'customer'`,
		customerID, orgID, fullName, fullPhone, emailStr)
}

// ListCustomerContacts returns all contacts for a customer organization.
func (h *Handler) ListCustomerContacts(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	customerID, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("id must be a valid customer ID"))
		return
	}
	valid, err := validCustomer(r, h, customerID, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if !valid {
		services.Error(w, r, services.NotFound("customer not found"))
		return
	}
	activeOnly := r.URL.Query().Get("active") == "true"
	rows, err := h.DB.Query(r.Context(), `SELECT `+customerContactColumns+`
		FROM customer_contacts
		WHERE customer_org_id = $1 AND workspace_id = client_workspace_id($2)
		  AND (NOT $3 OR is_active)
		ORDER BY is_primary DESC, name`, customerID, p.OrgID, activeOnly)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []customerContactDTO{}
	for rows.Next() {
		c, err := scanCustomerContact(rows)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, c)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// CreateCustomerContact adds a contact person to a customer organization.
func (h *Handler) CreateCustomerContact(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if ok, perm, err := h.canManageOrganizationKind(r, p, "customer", "edit"); err != nil {
		services.Error(w, r, err)
		return
	} else if !ok {
		services.Error(w, r, services.Forbidden("missing permission: "+perm))
		return
	}
	customerID, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("id must be a valid customer ID"))
		return
	}
	valid, err := validCustomer(r, h, customerID, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if !valid {
		services.Error(w, r, services.NotFound("customer not found"))
		return
	}
	var req customerContactRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	name := ""
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
	}
	if name == "" {
		services.Error(w, r, services.BadRequest("contact name is required"))
		return
	}
	if !validContactEmail(req.Email) {
		services.Error(w, r, services.BadRequest("enter a valid email address"))
		return
	}
	countryCode := "+91"
	if req.CountryCode != nil && strings.TrimSpace(*req.CountryCode) != "" {
		countryCode = strings.TrimSpace(*req.CountryCode)
	}
	isPrimary := req.IsPrimary != nil && *req.IsPrimary
	isActive := req.IsActive == nil || *req.IsActive

	var id uuid.UUID
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		var existingCount int
		_ = tx.QueryRow(r.Context(), `SELECT count(*) FROM customer_contacts WHERE customer_org_id=$1 AND workspace_id=client_workspace_id($2) AND is_active`, customerID, p.OrgID).Scan(&existingCount)
		if existingCount == 0 && isActive {
			isPrimary = true
		}
		if isPrimary {
			if _, err := tx.Exec(r.Context(), `UPDATE customer_contacts SET is_primary=false, updated_at=now()
				WHERE customer_org_id=$1 AND workspace_id=client_workspace_id($2) AND is_primary`, customerID, p.OrgID); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(r.Context(), `
			INSERT INTO customer_contacts (
				workspace_id, customer_org_id, salutation, name, department, designation,
				country_code, phone, email, other_info, is_primary, is_active, created_by
			) VALUES (
				client_workspace_id($1), $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13
			) RETURNING id`,
			p.OrgID, customerID, ptrTrim(req.Salutation), name, ptrTrim(req.Department), ptrTrim(req.Designation),
			countryCode, ptrTrim(req.Phone), ptrTrim(req.Email), ptrTrim(req.OtherInfo), isPrimary, isActive, p.UserID).Scan(&id); err != nil {
			return err
		}
		syncPrimaryContactToCustomerSettings(r, tx, customerID, p.OrgID)
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "customer_contact", id, "create", "", name)
	services.JSON(w, http.StatusCreated, map[string]any{"id": id, "status": "created"})
}

// UpdateCustomerContact edits a customer contact person.
func (h *Handler) UpdateCustomerContact(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if ok, perm, err := h.canManageOrganizationKind(r, p, "customer", "edit"); err != nil {
		services.Error(w, r, err)
		return
	} else if !ok {
		services.Error(w, r, services.Forbidden("missing permission: "+perm))
		return
	}
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("id must be a valid contact ID"))
		return
	}
	var req customerContactRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if !validContactEmail(req.Email) {
		services.Error(w, r, services.BadRequest("enter a valid email address"))
		return
	}
	cur, err := scanCustomerContact(h.DB.QueryRow(r.Context(), `SELECT `+customerContactColumns+`
		FROM customer_contacts WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID))
	if err != nil {
		services.Error(w, r, services.NotFound("customer contact not found"))
		return
	}
	if req.Name != nil {
		cur.Name = strings.TrimSpace(*req.Name)
		if cur.Name == "" {
			services.Error(w, r, services.BadRequest("contact name is required"))
			return
		}
	}
	if req.Salutation != nil {
		cur.Salutation = ptrTrim(req.Salutation)
	}
	if req.Department != nil {
		cur.Department = ptrTrim(req.Department)
	}
	if req.Designation != nil {
		cur.Designation = ptrTrim(req.Designation)
	}
	if req.CountryCode != nil && strings.TrimSpace(*req.CountryCode) != "" {
		cur.CountryCode = strings.TrimSpace(*req.CountryCode)
	}
	if req.Phone != nil {
		cur.Phone = ptrTrim(req.Phone)
	}
	if req.Email != nil {
		cur.Email = ptrTrim(req.Email)
	}
	if req.OtherInfo != nil {
		cur.OtherInfo = ptrTrim(req.OtherInfo)
	}
	if req.IsPrimary != nil {
		cur.IsPrimary = *req.IsPrimary
	}
	if req.IsActive != nil {
		cur.IsActive = *req.IsActive
		if !cur.IsActive {
			cur.IsPrimary = false
		}
	}

	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if cur.IsPrimary {
			if _, err := tx.Exec(r.Context(), `UPDATE customer_contacts SET is_primary=false, updated_at=now()
				WHERE customer_org_id=$1 AND workspace_id=client_workspace_id($2) AND id<>$3 AND is_primary`,
				cur.CustomerOrgID, p.OrgID, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(r.Context(), `
			UPDATE customer_contacts SET
				salutation=$3, name=$4, department=$5, designation=$6,
				country_code=$7, phone=$8, email=$9, other_info=$10,
				is_primary=$11, is_active=$12, updated_at=now()
			WHERE id=$1 AND workspace_id=client_workspace_id($2)`,
			id, p.OrgID, cur.Salutation, cur.Name, cur.Department, cur.Designation,
			cur.CountryCode, cur.Phone, cur.Email, cur.OtherInfo, cur.IsPrimary, cur.IsActive)
		if err != nil {
			return err
		}
		syncPrimaryContactToCustomerSettings(r, tx, cur.CustomerOrgID, p.OrgID)
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "customer_contact", id, "update", "", cur.Name)
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

// DeleteCustomerContact deletes a customer contact person.
func (h *Handler) DeleteCustomerContact(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if ok, perm, err := h.canManageOrganizationKind(r, p, "customer", "delete"); err != nil {
		services.Error(w, r, err)
		return
	} else if !ok {
		services.Error(w, r, services.Forbidden("missing permission: "+perm))
		return
	}
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("id must be a valid contact ID"))
		return
	}
	var customerOrgID uuid.UUID
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if err := tx.QueryRow(r.Context(), `DELETE FROM customer_contacts
			WHERE id=$1 AND workspace_id=client_workspace_id($2) RETURNING customer_org_id`, id, p.OrgID).Scan(&customerOrgID); err != nil {
			return services.NotFound("customer contact not found")
		}
		syncPrimaryContactToCustomerSettings(r, tx, customerOrgID, p.OrgID)
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "customer_contact", id, "delete", "", "")
	services.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func ptrTrim(s *string) *string {
	if s == nil {
		return nil
	}
	t := strings.TrimSpace(*s)
	if t == "" {
		return nil
	}
	return &t
}
