// Package handler — customer_locations.go: customer office, branch and site master.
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
	Lat             *float64 `json:"lat"`
	Lng             *float64 `json:"lng"`
	GeofenceRadiusM *float64 `json:"geofence_radius_m"`
	ContactPerson   *string  `json:"contact_person"`
	ContactPhone    *string  `json:"contact_phone"`
	IsPrimary       *bool    `json:"is_primary"`
	IsActive        *bool    `json:"is_active"`
}

type customerLocationDTO struct {
	ID              uuid.UUID `json:"id"`
	CustomerOrgID   uuid.UUID `json:"customer_org_id"`
	Name            string    `json:"name"`
	LocationType    string    `json:"location_type"`
	Address         string    `json:"address"`
	Lat             float64   `json:"lat"`
	Lng             float64   `json:"lng"`
	GeofenceRadiusM float64   `json:"geofence_radius_m"`
	ContactPerson   *string   `json:"contact_person"`
	ContactPhone    *string   `json:"contact_phone"`
	IsPrimary       bool      `json:"is_primary"`
	IsActive        bool      `json:"is_active"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

const customerLocationColumns = `id, customer_org_id, name, location_type, address, lat, lng,
	geofence_radius_m, contact_person, contact_phone, is_primary, is_active, created_at, updated_at`

type scanner interface {
	Scan(dest ...any) error
}

func scanCustomerLocation(row scanner) (customerLocationDTO, error) {
	var location customerLocationDTO
	err := row.Scan(&location.ID, &location.CustomerOrgID, &location.Name, &location.LocationType,
		&location.Address, &location.Lat, &location.Lng, &location.GeofenceRadiusM,
		&location.ContactPerson, &location.ContactPhone, &location.IsPrimary, &location.IsActive,
		&location.CreatedAt, &location.UpdatedAt)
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
	if req.Lat != nil {
		location.Lat = *req.Lat
	}
	if req.Lng != nil {
		location.Lng = *req.Lng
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
	if req.IsPrimary != nil {
		location.IsPrimary = *req.IsPrimary
	}
	if req.IsActive != nil {
		location.IsActive = *req.IsActive
	}
}

func validateCustomerLocation(location customerLocationDTO) string {
	if strings.TrimSpace(location.Name) == "" || len([]rune(location.Name)) > 200 {
		return "name is required and must not exceed 200 characters"
	}
	switch location.LocationType {
	case "office", "branch", "site", "other":
	default:
		return "location_type must be office, branch, site or other"
	}
	if len([]rune(location.Address)) > 2000 {
		return "address must not exceed 2000 characters"
	}
	if math.IsNaN(location.Lat) || math.IsInf(location.Lat, 0) || location.Lat < -90 || location.Lat > 90 {
		return "lat must be between -90 and 90"
	}
	if math.IsNaN(location.Lng) || math.IsInf(location.Lng, 0) || location.Lng < -180 || location.Lng > 180 {
		return "lng must be between -180 and 180"
	}
	if location.Lat == 0 && location.Lng == 0 {
		return "select a real map location instead of 0,0"
	}
	if math.IsNaN(location.GeofenceRadiusM) || math.IsInf(location.GeofenceRadiusM, 0) || location.GeofenceRadiusM < 10 || location.GeofenceRadiusM > 100000 {
		return "geofence_radius_m must be between 10 and 100000"
	}
	if !location.IsActive && location.IsPrimary {
		return "an inactive location cannot be primary"
	}
	return ""
}

func validCustomer(r *http.Request, h *Handler, customerID uuid.UUID, orgID uuid.UUID) (bool, error) {
	var valid bool
	err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(
		SELECT 1 FROM organizations WHERE id=$1 AND workspace_id=client_workspace_id($2)
		AND kind='customer')`, customerID, orgID).Scan(&valid)
	return valid, err
}

// ListCustomerLocations is available to every authenticated workspace user so
// assigned field staff can select and navigate to a destination on mobile.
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

// CreateCustomerLocation adds a navigable office, branch, site or other point.
func (h *Handler) CreateCustomerLocation(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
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
	if msg := validateCustomerLocation(location); msg != "" {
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
	var id uuid.UUID
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		if location.IsPrimary {
			if _, err := tx.Exec(r.Context(), `UPDATE customer_locations SET is_primary=false,updated_at=now()
				WHERE customer_org_id=$1 AND workspace_id=client_workspace_id($2) AND is_primary`, customerID, p.OrgID); err != nil {
				return err
			}
		}
		return tx.QueryRow(r.Context(), `INSERT INTO customer_locations (
			customer_org_id,workspace_id,name,location_type,address,lat,lng,geofence_radius_m,
			contact_person,contact_phone,is_primary,is_active,created_by
		) VALUES ($1,client_workspace_id($2),$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		RETURNING id`, customerID, p.OrgID, location.Name, location.LocationType, location.Address,
			location.Lat, location.Lng, location.GeofenceRadiusM, location.ContactPerson,
			location.ContactPhone, location.IsPrimary, location.IsActive, p.UserID).Scan(&id)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "customer_location", id, "create", "", "")
	services.JSON(w, http.StatusCreated, map[string]any{"id": id, "status": "created"})
}

// UpdateCustomerLocation edits a destination or soft-deactivates/reactivates it.
// Existing visits retain their immutable destination snapshot.
func (h *Handler) UpdateCustomerLocation(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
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
	// A one-field status PATCH is enough for soft deletion; never leave an
	// inactive primary destination blocking selection of another primary.
	if req.IsActive != nil && !*req.IsActive {
		location.IsPrimary = false
	}
	if msg := validateCustomerLocation(location); msg != "" {
		services.Error(w, r, services.BadRequest(msg))
		return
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
			name=$3,location_type=$4,address=$5,lat=$6,lng=$7,geofence_radius_m=$8,
			contact_person=$9,contact_phone=$10,is_primary=$11,is_active=$12,updated_at=now()
			WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID,
			location.Name, location.LocationType, location.Address, location.Lat, location.Lng,
			location.GeofenceRadiusM, location.ContactPerson, location.ContactPhone,
			location.IsPrimary, location.IsActive)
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
