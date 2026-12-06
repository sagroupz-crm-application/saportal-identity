package handler

import (
	"math"
	"testing"

	"github.com/google/uuid"
)

func validTestCustomerLocation() customerLocationDTO {
	return customerLocationDTO{
		ID: uuid.New(), CustomerOrgID: uuid.New(), Name: "Chennai plant", LocationType: "site",
		Address: "Guindy, Chennai", Lat: 13.0067, Lng: 80.2206, GeofenceRadiusM: 200, IsActive: true,
	}
}

func TestValidateCustomerLocation(t *testing.T) {
	tests := []struct {
		name   string
		change func(*customerLocationDTO)
		valid  bool
	}{
		{name: "valid office", valid: true},
		{name: "branch", change: func(l *customerLocationDTO) { l.LocationType = "branch" }, valid: true},
		{name: "other", change: func(l *customerLocationDTO) { l.LocationType = "other" }, valid: true},
		{name: "missing name", change: func(l *customerLocationDTO) { l.Name = " " }},
		{name: "invalid type", change: func(l *customerLocationDTO) { l.LocationType = "warehouse" }},
		{name: "missing latitude", change: func(l *customerLocationDTO) { l.Lat = math.NaN() }},
		{name: "latitude range", change: func(l *customerLocationDTO) { l.Lat = 91 }},
		{name: "longitude range", change: func(l *customerLocationDTO) { l.Lng = -181 }},
		{name: "null island", change: func(l *customerLocationDTO) { l.Lat, l.Lng = 0, 0 }},
		{name: "small radius", change: func(l *customerLocationDTO) { l.GeofenceRadiusM = 0 }},
		{name: "inactive primary", change: func(l *customerLocationDTO) { l.IsActive, l.IsPrimary = false, true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			location := validTestCustomerLocation()
			if tt.change != nil {
				tt.change(&location)
			}
			if got := validateCustomerLocation(location) == ""; got != tt.valid {
				t.Fatalf("validateCustomerLocation() valid=%v, want %v: %s", got, tt.valid, validateCustomerLocation(location))
			}
		})
	}
}

func TestApplyCustomerLocationRequestKeepsSnapshotEditableFields(t *testing.T) {
	location := validTestCustomerLocation()
	name, kind, address := "  Madurai branch  ", "branch", "  Madurai  "
	lat, lng, radius := 9.9252, 78.1198, 350.0
	primary, active := true, false
	applyCustomerLocationRequest(&location, customerLocationRequest{
		Name: &name, LocationType: &kind, Address: &address, Lat: &lat, Lng: &lng,
		GeofenceRadiusM: &radius, IsPrimary: &primary, IsActive: &active,
	})
	if location.Name != "Madurai branch" || location.Address != "Madurai" || location.LocationType != "branch" {
		t.Fatalf("text fields were not normalized: %+v", location)
	}
	if location.Lat != lat || location.Lng != lng || location.GeofenceRadiusM != radius {
		t.Fatalf("map fields were not applied: %+v", location)
	}
	if !location.IsPrimary || location.IsActive {
		t.Fatal("status fields were not applied; validation must reject inactive primary")
	}
	if got := validateCustomerLocation(location); got == "" {
		t.Fatal("inactive primary location was unexpectedly accepted")
	}
}
