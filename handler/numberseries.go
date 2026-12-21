// Package handler — numberseries.go: workspace-scoped document numbering.
package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"identity/services"
)

var validNumberSeriesDocuments = map[string]bool{
	"lead": true, "opportunity": true, "quotation": true, "order": true,
	"customer": true, "service_order": true,
	"claim": true, "payslip": true, "employee_code": true,
}
var validNumberSeriesResets = map[string]bool{"never": true, "yearly": true, "monthly": true, "financial_year": true}
var validCounterScopes = map[string]bool{"workspace": true, "per_prefix": true}
var numberPartPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{0,24}$`)
var templateTokenPattern = regexp.MustCompile(`\{[^{}]*\}`)
var validNumberTemplateTokens = map[string]bool{
	"prefix": true, "company": true, "yyyy": true, "yy": true, "mm": true,
	"dd": true, "fy": true, "seq": true, "employee_code": true, "segment": true, "group": true,
}

type numberSeries struct {
	ID             uuid.UUID `json:"id"`
	DocumentType   string    `json:"document_type"`
	Prefix         string    `json:"prefix"`
	CompanyCode    string    `json:"company_code"`
	Padding        int       `json:"padding"`
	NextValue      int64     `json:"next_value"`
	ResetPolicy    string    `json:"reset_policy"`
	CounterScope   string    `json:"counter_scope"`
	FormatTemplate string    `json:"format_template"`
	PeriodKey      string    `json:"period_key"`
	IsActive       bool      `json:"is_active"`
	UpdatedAt      time.Time `json:"updated_at"`
	Preview        string    `json:"preview"`
}

type numberSeriesRequest struct {
	Prefix         string `json:"prefix"`
	CompanyCode    string `json:"company_code"`
	Padding        int    `json:"padding"`
	NextValue      int64  `json:"next_value"`
	ResetPolicy    string `json:"reset_policy"`
	CounterScope   string `json:"counter_scope"`
	FormatTemplate string `json:"format_template"`
	IsActive       bool   `json:"is_active"`
}

const numberSeriesSelect = `SELECT id,document_type,prefix,company_code,padding,next_value,
	reset_policy,COALESCE(counter_scope,'workspace'),format_template,COALESCE(period_key,''),is_active,updated_at FROM number_series`

func scanNumberSeries(scanner interface{ Scan(...any) error }) (numberSeries, error) {
	var series numberSeries
	err := scanner.Scan(&series.ID, &series.DocumentType, &series.Prefix, &series.CompanyCode,
		&series.Padding, &series.NextValue, &series.ResetPolicy, &series.CounterScope, &series.FormatTemplate,
		&series.PeriodKey, &series.IsActive, &series.UpdatedAt)
	series.Preview = renderNumberPreview(series, time.Now(), nil)
	return series, err
}

func validateNumberSeries(documentType string, req *numberSeriesRequest) error {
	if !validNumberSeriesDocuments[documentType] {
		return services.BadRequest("unsupported number-series document type")
	}
	req.Prefix = strings.TrimSpace(req.Prefix)
	req.CompanyCode = strings.TrimSpace(req.CompanyCode)
	req.FormatTemplate = strings.TrimSpace(req.FormatTemplate)
	if !numberPartPattern.MatchString(req.Prefix) || !numberPartPattern.MatchString(req.CompanyCode) {
		return services.BadRequest("prefix and company code allow only letters, digits, dot, underscore and hyphen (maximum 24)")
	}
	if req.Padding < 1 || req.Padding > 12 || req.NextValue < 1 || req.NextValue > 1000000000000 {
		return services.BadRequest("padding must be 1-12 and next value must be a positive integer")
	}
	if !validNumberSeriesResets[req.ResetPolicy] {
		return services.BadRequest("reset policy must be never, yearly, monthly or financial_year")
	}
	req.CounterScope = strings.TrimSpace(req.CounterScope)
	if req.CounterScope == "" {
		req.CounterScope = "workspace"
	}
	if !validCounterScopes[req.CounterScope] {
		return services.BadRequest("counter scope must be workspace or per_prefix")
	}
	if req.FormatTemplate == "" || len(req.FormatTemplate) > 200 || strings.Count(req.FormatTemplate, "{seq}") != 1 {
		return services.BadRequest("format template must contain exactly one {seq} token and at most 200 characters")
	}
	for _, match := range templateTokenPattern.FindAllStringSubmatch(req.FormatTemplate, -1) {
		token := strings.TrimSuffix(strings.TrimPrefix(match[0], "{"), "}")
		if !validNumberTemplateTokens[token] {
			return services.BadRequest("unknown number-series token: " + match[0])
		}
	}
	withoutTokens := templateTokenPattern.ReplaceAllString(req.FormatTemplate, "")
	if strings.ContainsAny(withoutTokens, "{}") || strings.ContainsAny(req.FormatTemplate, "\r\n\t") {
		return services.BadRequest("format template contains invalid braces or control characters")
	}
	return nil
}

func renderNumberPreview(series numberSeries, at time.Time, context map[string]string) string {
	sequence := fmt.Sprintf("%0*d", series.Padding, series.NextValue)
	year := at.Year()
	if at.Month() < time.April {
		year--
	}
	replacements := map[string]string{
		"prefix": series.Prefix, "company": series.CompanyCode,
		"yyyy": at.Format("2006"), "yy": at.Format("06"), "mm": at.Format("01"),
		"dd": at.Format("02"), "fy": fmt.Sprintf("%02d%02d", year%100, (year+1)%100), "seq": sequence,
		"employee_code": "210", "segment": "D", "group": "SA",
	}
	for key, value := range context {
		if _, ok := replacements[key]; ok {
			replacements[key] = value
		}
	}
	result := series.FormatTemplate
	for key, value := range replacements {
		result = strings.ReplaceAll(result, "{"+key+"}", value)
	}
	return result
}

// ListNumberSeries returns only explicitly configured rows; the UI supplies
// document metadata and identifies legacy fallback behavior for missing rows.
func (h *Handler) ListNumberSeries(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	out := []numberSeries{}
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		rows, err := q.Query(r.Context(), numberSeriesSelect+`
			WHERE workspace_id=client_workspace_id($1) ORDER BY document_type`, p.OrgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			series, err := scanNumberSeries(rows)
			if err != nil {
				return err
			}
			out = append(out, series)
		}
		return rows.Err()
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out, "supported_documents": []string{"lead", "opportunity", "quotation", "order", "customer", "service_order", "claim", "payslip", "employee_code"}})
}

// PutNumberSeries creates or replaces one complete series definition. Number
// allocation itself never passes through this Administration endpoint.
func (h *Handler) PutNumberSeries(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	documentType := r.PathValue("document_type")
	var req numberSeriesRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := validateNumberSeries(documentType, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	var result numberSeries
	var previous string
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(q services.Querier) error {
		var old json.RawMessage
		_ = q.QueryRow(r.Context(), `SELECT to_jsonb(ns) FROM number_series ns
			WHERE workspace_id=client_workspace_id($1) AND document_type=$2`, p.OrgID, documentType).Scan(&old)
		previous = string(old)
		return q.QueryRow(r.Context(), `INSERT INTO number_series
			(workspace_id,document_type,prefix,company_code,padding,next_value,reset_policy,counter_scope,format_template,is_active)
			VALUES(client_workspace_id($1),$2,$3,$4,$5,$6,$7,$10,$8,$9)
			ON CONFLICT(workspace_id,document_type) DO UPDATE SET
			prefix=EXCLUDED.prefix,company_code=EXCLUDED.company_code,padding=EXCLUDED.padding,
			next_value=EXCLUDED.next_value,reset_policy=EXCLUDED.reset_policy,counter_scope=EXCLUDED.counter_scope,
			format_template=EXCLUDED.format_template,is_active=EXCLUDED.is_active,updated_at=now()
			RETURNING id`, p.OrgID, documentType, req.Prefix, req.CompanyCode, req.Padding,
			req.NextValue, req.ResetPolicy, req.FormatTemplate, req.IsActive, req.CounterScope).Scan(&result.ID)
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	result.DocumentType, result.Prefix, result.CompanyCode = documentType, req.Prefix, req.CompanyCode
	result.Padding, result.NextValue, result.ResetPolicy, result.CounterScope = req.Padding, req.NextValue, req.ResetPolicy, req.CounterScope
	result.FormatTemplate, result.IsActive = req.FormatTemplate, req.IsActive
	result.Preview = renderNumberPreview(result, time.Now(), nil)
	newValue, _ := json.Marshal(result)
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "number_series", result.ID, "configure", previous, string(newValue))
	services.JSON(w, http.StatusOK, map[string]any{"data": result})
}
