// Package handler — customer_locations.go: customer office, branch, site,
// billing/shipping address and Zoho Books-style area master.
package handler

import (
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"identity/services"
)

type customerLocationRequest struct {
	Name            *string  `json:"name"`
	LocationType    *string  `json:"location_type"`
	Address         *string  `json:"address"`
	MainLocation    *string  `json:"main_location"`
	SubLocation     *string  `json:"sub_location"`
	City            *string  `json:"city"`
	State           *string  `json:"state"`
	Pincode         *string  `json:"pincode"`
	GSTIN           *string  `json:"gstin"`
	District        *string  `json:"district"`
	Lat             *float64 `json:"lat"`
	Lng             *float64 `json:"lng"`
	SkipGPS         *bool    `json:"skip_gps"`
	GeofenceRadiusM *float64 `json:"geofence_radius_m"`
	ContactPerson   *string  `json:"contact_person"`
	ContactPhone    *string  `json:"contact_phone"`
	ContactEmail    *string  `json:"contact_email"`
	IsBilling       *bool    `json:"is_billing"`
	IsShipping      *bool    `json:"is_shipping"`
	IsPrimary       *bool    `json:"is_primary"`
	IsActive        *bool    `json:"is_active"`
}

type customerLocationDTO struct {
	ID              uuid.UUID `json:"id"`
	CustomerOrgID   uuid.UUID `json:"customer_org_id"`
	Name            string    `json:"name"`
	LocationType    string    `json:"location_type"`
	Address         string    `json:"address"`
	MainLocation    string    `json:"main_location"`
	SubLocation     string    `json:"sub_location"`
	City            string    `json:"city"`
	State           string    `json:"state"`
	Pincode         string    `json:"pincode"`
	GSTIN           string    `json:"gstin"`
	District        string    `json:"district"`
	Lat             float64   `json:"lat"`
	Lng             float64   `json:"lng"`
	HasGPS          bool      `json:"has_gps"`
	SkipGPS         bool      `json:"-"`
	GeofenceRadiusM float64   `json:"geofence_radius_m"`
	ContactPerson   *string   `json:"contact_person"`
	ContactPhone    *string   `json:"contact_phone"`
	ContactEmail    string    `json:"contact_email"`
	IsBilling       bool      `json:"is_billing"`
	IsShipping      bool      `json:"is_shipping"`
	IsPrimary       bool      `json:"is_primary"`
	IsActive        bool      `json:"is_active"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

const customerLocationColumns = `id, customer_org_id, name, location_type, address,
	COALESCE(main_location,''), COALESCE(sub_location,''), COALESCE(city,''), COALESCE(state,''),
	COALESCE(pincode,''), COALESCE(gstin,''), COALESCE(district,''),
	lat, lng, geofence_radius_m, contact_person, contact_phone, COALESCE(contact_email,''),
	COALESCE(is_billing,false), COALESCE(is_shipping,false), is_primary, is_active, created_at, updated_at`

type scanner interface {
	Scan(dest ...any) error
}

func scanCustomerLocation(row scanner) (customerLocationDTO, error) {
	var location customerLocationDTO
	var latPtr, lngPtr *float64
	err := row.Scan(&location.ID, &location.CustomerOrgID, &location.Name, &location.LocationType,
		&location.Address, &location.MainLocation, &location.SubLocation, &location.City, &location.State,
		&location.Pincode, &location.GSTIN, &location.District,
		&latPtr, &lngPtr, &location.GeofenceRadiusM,
		&location.ContactPerson, &location.ContactPhone, &location.ContactEmail,
		&location.IsBilling, &location.IsShipping, &location.IsPrimary, &location.IsActive,
		&location.CreatedAt, &location.UpdatedAt)
	if latPtr != nil && lngPtr != nil {
		location.Lat = *latPtr
		location.Lng = *lngPtr
		location.HasGPS = true
	} else {
		location.SkipGPS = true
	}
	return location, err
}

func optionalText(value string) *string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return &value
}

func applyCustomerLocationRequest(location *customerLocationDTO, req customerLocationRequest) {
	if req.Name != nil {
		location.Name = strings.TrimSpace(*req.Name)
	}
	if req.LocationType != nil {
		location.LocationType = strings.TrimSpace(*req.LocationType)
	}
	if req.Address != nil {
		location.Address = strings.TrimSpace(*req.Address)
	}
	if req.MainLocation != nil {
		location.MainLocation = strings.TrimSpace(*req.MainLocation)
	}
	if req.SubLocation != nil {
		location.SubLocation = strings.TrimSpace(*req.SubLocation)
	}
	if req.City != nil {
		location.City = strings.TrimSpace(*req.City)
	}
	if req.State != nil {
		location.State = strings.TrimSpace(*req.State)
	}
	if req.Pincode != nil {
		location.Pincode = strings.TrimSpace(*req.Pincode)
	}
	if req.GSTIN != nil {
		location.GSTIN = strings.TrimSpace(*req.GSTIN)
	}
	if req.District != nil {
		location.District = strings.TrimSpace(*req.District)
	}
	if req.SkipGPS != nil {
		location.SkipGPS = *req.SkipGPS
		if location.SkipGPS {
			location.HasGPS = false
		}
	}
	if req.Lat != nil {
		location.Lat = *req.Lat
		location.HasGPS = true
		location.SkipGPS = false
	}
	if req.Lng != nil {
		location.Lng = *req.Lng
		location.HasGPS = true
		location.SkipGPS = false
	}
	if req.GeofenceRadiusM != nil {
		location.GeofenceRadiusM = *req.GeofenceRadiusM
	}
	if req.ContactPerson != nil {
		location.ContactPerson = optionalText(*req.ContactPerson)
	}
	if req.ContactPhone != nil {
		location.ContactPhone = optionalText(*req.ContactPhone)
	}
	if req.ContactEmail != nil {
		location.ContactEmail = strings.TrimSpace(*req.ContactEmail)
	}
	if req.IsBilling != nil {
		location.IsBilling = *req.IsBilling
	}
	if req.IsShipping != nil {
		location.IsShipping = *req.IsShipping
	}
	if req.IsPrimary != nil {
		location.IsPrimary = *req.IsPrimary
	}
	if req.IsActive != nil {
		location.IsActive = *req.IsActive
	}
}

func validateCustomerLocation(location customerLocationDTO) string {
	return validateCustomerLocationWithCustomType(location, false)
}

func validateCustomerLocationWithCustomType(location customerLocationDTO, allowCustomType bool) string {
	if strings.TrimSpace(location.Name) == "" || len([]rune(location.Name)) > 200 {
		return "name is required and must not exceed 200 characters"
	}
	if !allowCustomType {
		switch location.LocationType {
		case "office", "branch", "site", "billing", "shipping", "other":
		default:
			return "location_type must be office, branch, site, billing, shipping or other"
		}
	} else if strings.TrimSpace(location.LocationType) == "" || len([]rune(location.LocationType)) > 80 {
		return "location_type is required and must not exceed 80 characters"
	}
	if len([]rune(location.Address)) > 2000 {
		return "address must not exceed 2000 characters"
	}
	if !location.SkipGPS {
		if math.IsNaN(location.Lat) || math.IsInf(location.Lat, 0) || location.Lat < -90 || location.Lat > 90 {
			return "lat must be between -90 and 90"
		}
		if math.IsNaN(location.Lng) || math.IsInf(location.Lng, 0) || location.Lng < -180 || location.Lng > 180 {
			return "lng must be between -180 and 180"
		}
		if location.Lat == 0 && location.Lng == 0 {
			return "select a real map location instead of 0,0"
		}
	}
	if math.IsNaN(location.GeofenceRadiusM) || math.IsInf(location.GeofenceRadiusM, 0) || location.GeofenceRadiusM < 10 || location.GeofenceRadiusM > 100000 {
		return "geofence_radius_m must be between 10 and 100000"
	}
	if !location.IsActive && location.IsPrimary {
		return "an inactive location cannot be primary"
	}
	return ""
}

func (h *Handler) validPicklistLocationType(r *http.Request, orgID uuid.UUID, locType string) bool {
	var ok bool
	_ = h.DB.QueryRow(r.Context(), `SELECT EXISTS(
		SELECT 1 FROM crm_picklists
		WHERE workspace_id = client_workspace_id($1)
		  AND category = 'location_type'
		  AND is_active
		  AND lower(code) = lower($2))`, orgID, locType).Scan(&ok)
	return ok
}

func validCustomer(r *http.Request, h *Handler, customerID uuid.UUID, orgID uuid.UUID) (bool, error) {
	var valid bool
	err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(
		SELECT 1 FROM organizations WHERE id=$1 AND workspace_id=client_workspace_id($2)
		AND kind='customer')`, customerID, orgID).Scan(&valid)
	return valid, err
}

// ListCustomerLocations is available to every authenticated workspace user so
// assigned field staff and CRM forms can select customer locations and areas.
func (h *Handler) ListCustomerLocations(w http.ResponseWriter, r *http.Request) {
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
	rows, err := h.DB.Query(r.Context(), `SELECT `+customerLocationColumns+`
		FROM customer_locations
		WHERE customer_org_id=$1 AND workspace_id=client_workspace_id($2)
		  AND (NOT $3 OR is_active)
		ORDER BY is_primary DESC, name`, customerID, p.OrgID, activeOnly)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []customerLocationDTO{}
	for rows.Next() {
		location, err := scanCustomerLocation(rows)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, location)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// CreateCustomerLocation adds an office, branch, site, billing/shipping address or area.
func (h *Handler) CreateCustomerLocation(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if ok, perm, err := h.canManageOrganizationKind(r, p, "customer", "create"); err != nil {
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
	var req customerLocationRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	location := customerLocationDTO{
		CustomerOrgID: customerID, LocationType: "office", Lat: math.NaN(), Lng: math.NaN(),
		GeofenceRadiusM: 200, IsActive: true,
	}
	applyCustomerLocationRequest(&location, req)
	if msg := validateCustomerLocationWithCustomType(location, true); msg != "" {
		services.Error(w, r, services.BadRequest(msg))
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
	var latArg, lngArg any
	if !location.SkipGPS {
		latArg, lngArg = location.Lat, location.Lng
	}
	var id uuid.UUID
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if location.IsPrimary {
			if _, err := tx.Exec(r.Context(), `UPDATE customer_locations SET is_primary=false,updated_at=now()
				WHERE customer_org_id=$1 AND workspace_id=client_workspace_id($2) AND is_primary`, customerID, p.OrgID); err != nil {
				return err
			}
		}
		return tx.QueryRow(r.Context(), `INSERT INTO customer_locations (
			customer_org_id,workspace_id,name,location_type,address,main_location,sub_location,
			city,state,pincode,gstin,district,lat,lng,geofence_radius_m,
			contact_person,contact_phone,contact_email,is_billing,is_shipping,is_primary,is_active,created_by
		) VALUES ($1,client_workspace_id($2),$3,$4,$5,$16,$17,$18,$19,$20,$21,$14,$6,$7,$8,$9,$10,$15,$22,$23,$11,$12,$13)
		RETURNING id`, customerID, p.OrgID, location.Name, location.LocationType, location.Address,
			latArg, lngArg, location.GeofenceRadiusM, location.ContactPerson,
			location.ContactPhone, location.IsPrimary, location.IsActive, p.UserID,
			location.District, location.ContactEmail,
			location.MainLocation, location.SubLocation, location.City, location.State,
			location.Pincode, location.GSTIN, location.IsBilling, location.IsShipping).Scan(&id)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "customer_location", id, "create", "", "")
	services.JSON(w, http.StatusCreated, map[string]any{"id": id, "status": "created"})
}

// UpdateCustomerLocation edits a destination or soft-deactivates/reactivates it.
func (h *Handler) UpdateCustomerLocation(w http.ResponseWriter, r *http.Request) {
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
		services.Error(w, r, services.BadRequest("id must be a valid location ID"))
		return
	}
	var req customerLocationRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	location, err := scanCustomerLocation(h.DB.QueryRow(r.Context(), `SELECT `+customerLocationColumns+`
		FROM customer_locations WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID))
	if errors.Is(err, pgx.ErrNoRows) {
		services.Error(w, r, services.NotFound("customer location not found"))
		return
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	applyCustomerLocationRequest(&location, req)
	if req.IsActive != nil && !*req.IsActive {
		location.IsPrimary = false
	}
	if msg := validateCustomerLocationWithCustomType(location, true); msg != "" {
		services.Error(w, r, services.BadRequest(msg))
		return
	}
	var latArg, lngArg any
	if !location.SkipGPS {
		latArg, lngArg = location.Lat, location.Lng
	}
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if location.IsPrimary {
			if _, err := tx.Exec(r.Context(), `UPDATE customer_locations SET is_primary=false,updated_at=now()
				WHERE customer_org_id=$1 AND workspace_id=client_workspace_id($2) AND id<>$3 AND is_primary`,
				location.CustomerOrgID, p.OrgID, id); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(r.Context(), `UPDATE customer_locations SET
			name=$3,location_type=$4,address=$5,main_location=$15,sub_location=$16,
			city=$17,state=$18,pincode=$19,gstin=$20,district=$13,lat=$6,lng=$7,geofence_radius_m=$8,
			contact_person=$9,contact_phone=$10,contact_email=$14,is_billing=$21,is_shipping=$22,
			is_primary=$11,is_active=$12,updated_at=now()
			WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID,
			location.Name, location.LocationType, location.Address, latArg, lngArg,
			location.GeofenceRadiusM, location.ContactPerson, location.ContactPhone,
			location.IsPrimary, location.IsActive, location.District, location.ContactEmail,
			location.MainLocation, location.SubLocation, location.City, location.State,
			location.Pincode, location.GSTIN, location.IsBilling, location.IsShipping)
		if err == nil && tag.RowsAffected() == 0 {
			return services.NotFound("customer location not found")
		}
		return err
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "customer_location", id, "update", "", "")
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}
