package handler

import (
	"strings"
	"testing"
	"time"
)

func validSeriesRequest() numberSeriesRequest {
	return numberSeriesRequest{Prefix: "O", CompanyCode: "SA", Padding: 4, NextValue: 7, ResetPolicy: "financial_year", FormatTemplate: "{prefix}-{company}-{fy}-{seq}", IsActive: true}
}

func TestNumberSeriesValidation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*numberSeriesRequest)
		valid  bool
	}{
		{name: "valid", mutate: func(*numberSeriesRequest) {}, valid: true},
		{name: "missing sequence", mutate: func(r *numberSeriesRequest) { r.FormatTemplate = "{prefix}-{yyyy}" }},
		{name: "duplicate sequence", mutate: func(r *numberSeriesRequest) { r.FormatTemplate = "{seq}-{seq}" }},
		{name: "unknown token", mutate: func(r *numberSeriesRequest) { r.FormatTemplate = "{prefix}-{sql}-{seq}" }},
		{name: "unclosed token", mutate: func(r *numberSeriesRequest) { r.FormatTemplate = "{prefix-{seq}" }},
		{name: "bad padding", mutate: func(r *numberSeriesRequest) { r.Padding = 13 }},
		{name: "bad next value", mutate: func(r *numberSeriesRequest) { r.NextValue = 0 }},
		{name: "bad reset", mutate: func(r *numberSeriesRequest) { r.ResetPolicy = "daily" }},
		{name: "bad prefix", mutate: func(r *numberSeriesRequest) { r.Prefix = "BAD;DROP" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := validSeriesRequest()
			test.mutate(&req)
			err := validateNumberSeries("opportunity", &req)
			if (err == nil) != test.valid {
				t.Fatalf("validateNumberSeries() error=%v, expected valid=%v", err, test.valid)
			}
		})
	}
	if err := validateNumberSeries("unsupported", &numberSeriesRequest{}); err == nil {
		t.Fatal("unsupported document type was accepted")
	}
}

func TestRenderNumberPreview(t *testing.T) {
	series := validSeriesRequest()
	configured := numberSeries{Prefix: series.Prefix, CompanyCode: series.CompanyCode, Padding: series.Padding,
		NextValue: series.NextValue, FormatTemplate: "{prefix}-{employee_code}-{fy}-{company}-{segment}-{seq}"}
	at := time.Date(2027, time.February, 2, 12, 0, 0, 0, time.UTC)
	got := renderNumberPreview(configured, at, map[string]string{"employee_code": "130", "segment": "D"})
	if got != "O-130-2627-SA-D-0007" {
		t.Fatalf("unexpected preview %q", got)
	}
	if strings.Contains(renderNumberPreview(numberSeries{FormatTemplate: "{prefix}-{yyyy}-{mm}-{dd}-{seq}", Padding: 2, NextValue: 3}, at, nil), "{") {
		t.Fatal("preview retained a template token")
	}
}
