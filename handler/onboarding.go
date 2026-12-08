// Package handler — onboarding.go: employee self-onboarding. HR creates the
// account with a target role; the employee completes a configurable
// registration (sections + document checklist) and HR validates it, which
// activates the real role. The document size limit is configurable but never
// above MaxFileMB.
package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"identity/services"
)

// MaxFileMB is the hard ceiling for a single onboarding document, even when
// an admin configures a higher value.
const MaxFileMB = 2.0

const onboardingSettingsKey = "onboarding"

type onboardingField struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Type     string `json:"type"` // text | number | date | select
	Required bool   `json:"required"`
	Options  []string `json:"options,omitempty"`
	// Note is HR-written guidance shown under the field in the wizard.
	Note     string `json:"note,omitempty"`
}

type onboardingSection struct {
	Key        string            `json:"key"`
	Label      string            `json:"label"`
	Enabled    bool              `json:"enabled"`
	Repeatable bool              `json:"repeatable,omitempty"`
	Fields     []onboardingField `json:"fields"`
}

type onboardingDoc struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Required bool   `json:"required"`
	// Note is HR-written guidance shown on the document checklist.
	Note     string `json:"note,omitempty"`
}

type onboardingConfig struct {
	MaxFileMB float64             `json:"max_file_mb"`
	Sections  []onboardingSection `json:"sections"`
	Documents []onboardingDoc     `json:"documents"`
}

var defaultOnboardingConfig = onboardingConfig{
	MaxFileMB: MaxFileMB,
	Sections: []onboardingSection{
		{Key: "personal", Label: "Personal details", Enabled: true, Fields: []onboardingField{
			{Key: "full_name", Label: "Full name (as per documents)", Type: "text", Required: true},
			{Key: "date_of_birth", Label: "Date of birth", Type: "date", Required: true},
			{Key: "gender", Label: "Gender", Type: "select", Required: true, Options: []string{"Male", "Female", "Other"}},
			{Key: "blood_group", Label: "Blood group", Type: "text"},
			{Key: "personal_phone", Label: "Personal mobile", Type: "text", Required: true},
			{Key: "personal_email", Label: "Personal email", Type: "text"},
			{Key: "current_address", Label: "Current address", Type: "text", Required: true},
			{Key: "permanent_address", Label: "Permanent address", Type: "text"},
			{Key: "emergency_contact_name", Label: "Emergency contact name", Type: "text", Required: true},
			{Key: "emergency_contact_phone", Label: "Emergency contact number", Type: "text", Required: true},
		}},
		{Key: "education", Label: "Education", Enabled: true, Repeatable: true, Fields: []onboardingField{
			{Key: "degree", Label: "Degree / qualification", Type: "text", Required: true},
			{Key: "institution", Label: "Institution / board", Type: "text", Required: true},
			{Key: "year_of_passing", Label: "Year of passing", Type: "number"},
			{Key: "percentage", Label: "Percentage / CGPA", Type: "text"},
		}},
		{Key: "experience", Label: "Experience", Enabled: true, Repeatable: true, Fields: []onboardingField{
			{Key: "company", Label: "Company", Type: "text", Required: true},
			{Key: "designation", Label: "Designation", Type: "text", Required: true},
			{Key: "from_date", Label: "From", Type: "date", Required: true},
			{Key: "to_date", Label: "To", Type: "date"},
			{Key: "ctc", Label: "CTC (per annum)", Type: "text"},
		}},
		{Key: "family", Label: "Family & insurance", Enabled: true, Fields: []onboardingField{
			{Key: "father_name", Label: "Father's name", Type: "text"},
			{Key: "mother_name", Label: "Mother's name", Type: "text"},
			{Key: "spouse_name", Label: "Spouse's name", Type: "text"},
			{Key: "children", Label: "Children (names & ages)", Type: "text"},
			{Key: "insurance_provider", Label: "Insurance provider", Type: "text"},
			{Key: "policy_number", Label: "Policy number", Type: "text"},
		}},
		{Key: "nominee", Label: "Nominee details", Enabled: true, Fields: []onboardingField{
			{Key: "nominee_name", Label: "Nominee name", Type: "text", Required: true},
			{Key: "nominee_relation", Label: "Relationship", Type: "text", Required: true},
			{Key: "nominee_dob", Label: "Nominee date of birth", Type: "date", Required: true},
			{Key: "nominee_phone", Label: "Nominee phone", Type: "text"},
			{Key: "nominee_address", Label: "Nominee address", Type: "text"},
		}},
	},
	Documents: []onboardingDoc{
		{Key: "photo", Label: "Passport size photograph", Required: true},
		{Key: "aadhaar", Label: "Aadhaar card", Required: true},
		{Key: "pan", Label: "PAN card", Required: true},
		{Key: "bank_proof", Label: "Bank proof / cancelled cheque", Required: true},
		{Key: "offer_letter", Label: "Signed offer letter", Required: false},
		{Key: "previous_payslip", Label: "Previous employment payslip", Required: false},
	},
}

var slugRE = regexp.MustCompile(`^[a-z0-9_]+$`)

// loadOnboardingConfig merges org_settings over the built-in defaults.
func (h *Handler) loadOnboardingConfig(ctx context.Context, orgID uuid.UUID) onboardingConfig {
	cfg := defaultOnboardingConfig
	var raw string
	err := h.DB.QueryRow(ctx, `SELECT value::text FROM org_settings WHERE org_id = $1 AND key = $2`, orgID, onboardingSettingsKey).Scan(&raw)
	if err != nil || raw == "" {
		return cfg
	}
	var stored onboardingConfig
	if json.Unmarshal([]byte(raw), &stored) != nil {
		return cfg
	}
	if stored.MaxFileMB <= 0 || stored.MaxFileMB > MaxFileMB {
		stored.MaxFileMB = MaxFileMB
	}
	if len(stored.Sections) == 0 {
		stored.Sections = cfg.Sections
	}
	if len(stored.Documents) == 0 {
		stored.Documents = cfg.Documents
	}
	return stored
}

// GetOnboardingConfig returns the merged onboarding configuration. Every
// signed-in employee needs it to render the wizard.
func (h *Handler) GetOnboardingConfig(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	services.JSON(w, http.StatusOK, map[string]any{"data": h.loadOnboardingConfig(r.Context(), p.OrgID)})
}

// PutOnboardingConfig validates and stores the onboarding configuration.
// The per-file MB limit is configurable but never above MaxFileMB.
func (h *Handler) PutOnboardingConfig(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var cfg onboardingConfig
	if err := services.Decode(r, &cfg); err != nil {
		services.Error(w, r, err)
		return
	}
	if cfg.MaxFileMB <= 0 {
		cfg.MaxFileMB = MaxFileMB
	}
	if cfg.MaxFileMB > MaxFileMB {
		services.Error(w, r, services.BadRequest(fmt.Sprintf("file size limit cannot exceed %.0f MB", MaxFileMB)))
		return
	}
	for i, s := range cfg.Sections {
		if !slugRE.MatchString(s.Key) {
			services.Error(w, r, services.BadRequest(fmt.Sprintf("section %d has an invalid key (lowercase letters, numbers, underscores)", i+1)))
			return
		}
		for _, f := range s.Fields {
			if !slugRE.MatchString(f.Key) {
				services.Error(w, r, services.BadRequest(fmt.Sprintf("field %q in section %q has an invalid key", f.Label, s.Label)))
				return
			}
			if f.Type == "" {
				f.Type = "text"
			}
			if len(f.Note) > 300 {
				services.Error(w, r, services.BadRequest(fmt.Sprintf("note for field %q is too long (max 300 characters)", f.Label)))
				return
			}
		}
	}
	seen := map[string]bool{}
	for _, d := range cfg.Documents {
		if len(d.Note) > 300 {
			services.Error(w, r, services.BadRequest(fmt.Sprintf("note for document %q is too long (max 300 characters)", d.Label)))
			return
		}
		if !slugRE.MatchString(d.Key) {
			services.Error(w, r, services.BadRequest(fmt.Sprintf("document key %q is invalid (lowercase letters, numbers, underscores)", d.Key)))
			return
		}
		if seen[d.Key] {
			services.Error(w, r, services.BadRequest("duplicate document key "+d.Key))
			return
		}
		seen[d.Key] = true
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.DB.Exec(r.Context(), `
		INSERT INTO org_settings (org_id, key, value, updated_by) VALUES ($1,$2,$3,$4)
		ON CONFLICT (org_id, key) DO UPDATE SET value = $3, updated_at = now(), updated_by = $4`,
		p.OrgID, onboardingSettingsKey, string(raw), p.UserID); err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": cfg})
}

type onboardingDocumentRow struct {
	DocKey      string `json:"doc_key"`
	DocLabel    string `json:"doc_label"`
	FileKey     string `json:"file_key"`
	FileName    string `json:"file_name"`
	FileSize    int64  `json:"file_size"`
	ContentType string `json:"content_type"`
	UploadedAt  string `json:"uploaded_at"`
}

// GetMyOnboarding returns the caller's onboarding state: status, target role,
// saved sections and uploaded documents.
func (h *Handler) GetMyOnboarding(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var status, targetRole string
	var submittedAt *string
	var sections json.RawMessage
	err := h.DB.QueryRow(r.Context(), `
		SELECT u.onboarding_status, COALESCE(u.onboarding_role, ''),
		       s.sections::text, s.submitted_at::text
		FROM users u
		LEFT JOIN onboarding_submissions s ON s.user_id = u.id
		WHERE u.id = $1`, p.UserID).Scan(&status, &targetRole, &sections, &submittedAt)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT doc_key, doc_label, file_key, file_name, file_size, content_type, uploaded_at::text
		FROM onboarding_documents WHERE user_id = $1 ORDER BY doc_key`, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	docs := []onboardingDocumentRow{}
	for rows.Next() {
		var d onboardingDocumentRow
		if err := rows.Scan(&d.DocKey, &d.DocLabel, &d.FileKey, &d.FileName, &d.FileSize, &d.ContentType, &d.UploadedAt); err != nil {
			services.Error(w, r, err)
			return
		}
		docs = append(docs, d)
	}
	out := map[string]any{"status": status, "target_role": targetRole, "documents": docs}
	if len(sections) > 0 && string(sections) != "null" {
		out["sections"] = sections
	}
	if submittedAt != nil {
		out["submitted_at"] = *submittedAt
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// SignOnboardingDocument validates a document against the configured
// checklist and size limit, then returns a pre-signed PUT URL.
func (h *Handler) SignOnboardingDocument(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if h.Blob == nil {
		services.Error(w, r, services.BadRequest("document storage is not configured"))
		return
	}
	var req struct {
		DocKey      string `json:"doc_key"`
		Filename    string `json:"filename"`
		ContentType string `json:"content_type"`
		SizeBytes   int64  `json:"size_bytes"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	cfg := h.loadOnboardingConfig(r.Context(), p.OrgID)
	var doc *onboardingDoc
	for i := range cfg.Documents {
		if cfg.Documents[i].Key == req.DocKey {
			doc = &cfg.Documents[i]
			break
		}
	}
	if doc == nil {
		services.Error(w, r, services.BadRequest("unknown document type "+req.DocKey))
		return
	}
	if req.SizeBytes <= 0 {
		services.Error(w, r, services.BadRequest("file size is required"))
		return
	}
	if float64(req.SizeBytes) > cfg.MaxFileMB*1024*1024 {
		services.Error(w, r, services.BadRequest(fmt.Sprintf("%s exceeds the %.1f MB limit", doc.Label, cfg.MaxFileMB)))
		return
	}
	if strings.TrimSpace(req.Filename) == "" {
		services.Error(w, r, services.BadRequest("filename is required"))
		return
	}
	if req.ContentType == "" {
		req.ContentType = "application/octet-stream"
	}
	safe := strings.Map(func(c rune) rune {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			return c
		}
		return '_'
	}, req.Filename)
	key := fmt.Sprintf("onboarding/%s/%s/%s-%s", p.OrgID, p.UserID, uuid.NewString()[:8], safe)
	url, err := h.Blob.UploadURL(r.Context(), key, req.ContentType)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.DB.Exec(r.Context(), `
		INSERT INTO onboarding_documents (workspace_id, org_id, user_id, doc_key, doc_label, file_key, file_name, file_size, content_type)
		VALUES (client_workspace_id($1), $1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (user_id, doc_key) DO UPDATE SET
		  doc_label = EXCLUDED.doc_label, file_key = EXCLUDED.file_key, file_name = EXCLUDED.file_name,
		  file_size = EXCLUDED.file_size, content_type = EXCLUDED.content_type, uploaded_at = now()`,
		p.OrgID, p.UserID, doc.Key, doc.Label, key, safe, req.SizeBytes, req.ContentType); err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"upload_url": url, "file_key": key})
}

// ViewOnboardingDocument returns a pre-signed GET URL for an uploaded
// document. The owner, or an HR/admin reviewer, may view it.
func (h *Handler) ViewOnboardingDocument(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if h.Blob == nil {
		services.Error(w, r, services.BadRequest("document storage is not configured"))
		return
	}
	var req struct {
		FileKey string `json:"file_key"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	var ownerID uuid.UUID
	err := h.DB.QueryRow(r.Context(), `
		SELECT user_id FROM onboarding_documents
		WHERE file_key = $1 AND workspace_id = client_workspace_id($2)`, req.FileKey, p.OrgID).Scan(&ownerID)
	if err != nil {
		services.Error(w, r, services.NotFound("document not found"))
		return
	}
	if ownerID != p.UserID && p.Role != services.RoleSuperAdmin && p.Role != services.RoleHRAdmin && p.Role != services.RoleMD {
		services.Error(w, r, services.Forbidden("you cannot view this document"))
		return
	}
	url, err := h.Blob.DownloadURL(r.Context(), req.FileKey)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"url": url})
}

// SubmitOnboarding saves the registration sections and moves the user to
// 'submitted'. Required documents must already be uploaded.
func (h *Handler) SubmitOnboarding(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		Sections map[string]json.RawMessage `json:"sections"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Sections == nil {
		req.Sections = map[string]json.RawMessage{}
	}
	cfg := h.loadOnboardingConfig(r.Context(), p.OrgID)

	// Required documents must be present.
	rows, err := h.DB.Query(r.Context(), `SELECT doc_key FROM onboarding_documents WHERE user_id = $1`, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	uploaded := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			services.Error(w, r, err)
			return
		}
		uploaded[k] = true
	}
	rows.Close()
	var missing []string
	for _, d := range cfg.Documents {
		if d.Required && !uploaded[d.Key] {
			missing = append(missing, d.Label)
		}
	}
	if len(missing) > 0 {
		services.Error(w, r, services.BadRequest("missing required documents: "+strings.Join(missing, ", ")))
		return
	}

	sectionsJSON, _ := json.Marshal(req.Sections)
	tag, err := h.DB.Exec(r.Context(), `
		INSERT INTO onboarding_submissions (workspace_id, org_id, user_id, sections, status, submitted_at, updated_at)
		VALUES (client_workspace_id($1), $1, $2, $3::jsonb, 'submitted', now(), now())
		ON CONFLICT (user_id) DO UPDATE SET
		  sections = EXCLUDED.sections, status = 'submitted', review_comment = '',
		  submitted_at = now(), updated_at = now()
		WHERE onboarding_submissions.status IN ('submitted','rejected')`,
		p.OrgID, p.UserID, string(sectionsJSON))
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.BadRequest("this onboarding has already been validated"))
		return
	}
	if _, err := h.DB.Exec(r.Context(), `UPDATE users SET onboarding_status = 'submitted', updated_at = now() WHERE id = $1`, p.UserID); err != nil {
		services.Error(w, r, err)
		return
	}
	// Notify HR admins for review.
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications(org_id, user_id, kind, title, body, link)
		SELECT $1, u.id, 'approval', 'Onboarding submitted: ' || u2.name,
		       u2.name || ' submitted the onboarding registration for review.', '/onboarding?review=1'
		FROM users u JOIN users u2 ON u2.id = $2
		WHERE u.is_active AND u.workspace_id = client_workspace_id($1)
		  AND u.role::text IN ('super_admin','hr_admin') AND u.id <> $2`, p.OrgID, p.UserID)
	services.JSON(w, http.StatusOK, map[string]any{"submitted": true})
}

type reviewRow struct {
	UserID      string          `json:"user_id"`
	Name        string          `json:"name"`
	Email       string          `json:"email"`
	EmployeeCode string         `json:"employee_code"`
	TargetRole  string          `json:"target_role"`
	Status      string          `json:"status"`
	Sections    json.RawMessage `json:"sections"`
	ReviewComment string        `json:"review_comment"`
	SubmittedAt string          `json:"submitted_at"`
	Documents   []onboardingDocumentRow `json:"documents"`
}

// ListOnboardingReview lists onboarding submissions for HR/admin review.
func (h *Handler) ListOnboardingReview(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "submitted"
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT u.id, u.name, COALESCE(u.email::text,''), COALESCE(u.employee_code,''),
		       COALESCE(u.onboarding_role, u.role::text, ''), s.status,
		       s.sections::text, s.review_comment, s.submitted_at::text
		FROM users u
		JOIN onboarding_submissions s ON s.user_id = u.id
		WHERE u.workspace_id = client_workspace_id($1) AND s.status = $2
		ORDER BY s.submitted_at`, p.OrgID, status)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []reviewRow{}
	for rows.Next() {
		var rr reviewRow
		var sections, submittedAt string
		if err := rows.Scan(&rr.UserID, &rr.Name, &rr.Email, &rr.EmployeeCode, &rr.TargetRole, &rr.Status, &sections, &rr.ReviewComment, &submittedAt); err != nil {
			services.Error(w, r, err)
			return
		}
		rr.Sections = json.RawMessage(sections)
		rr.SubmittedAt = submittedAt
		out = append(out, rr)
	}
	// Attach uploaded documents per user.
	for i := range out {
		drows, err := h.DB.Query(r.Context(), `
			SELECT doc_key, doc_label, file_key, file_name, file_size, content_type, uploaded_at::text
			FROM onboarding_documents WHERE user_id = $1 ORDER BY doc_key`, out[i].UserID)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		docs := []onboardingDocumentRow{}
		for drows.Next() {
			var d onboardingDocumentRow
			if err := drows.Scan(&d.DocKey, &d.DocLabel, &d.FileKey, &d.FileName, &d.FileSize, &d.ContentType, &d.UploadedAt); err != nil {
				services.Error(w, r, err)
				return
			}
			docs = append(docs, d)
		}
		drows.Close()
		out[i].Documents = docs
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// DecideOnboarding validates or rejects a submission. Validating activates
// the user's target role.
func (h *Handler) DecideOnboarding(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	userID := services.IDFromPath(r, "user_id")
	var req struct {
		Action  string `json:"action"` // validate | reject
		Comment string `json:"comment"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Action != "validate" && req.Action != "reject" {
		services.Error(w, r, services.BadRequest("action must be validate or reject"))
		return
	}
	uid, err := uuid.Parse(userID)
	if err != nil {
		services.Error(w, r, services.NotFound("user not found"))
		return
	}

	newStatus := map[string]string{"validate": "validated", "reject": "rejected"}[req.Action]
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE onboarding_submissions SET status = $2, review_comment = $3,
		  reviewed_by = $4, reviewed_at = now(), updated_at = now()
		WHERE user_id = $1 AND status = 'submitted'`, uid, newStatus, req.Comment, p.UserID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("submission not found or already reviewed"))
		return
	}

	if req.Action == "validate" {
		// Activate the target role: provisional employees become their real role.
		_, err = h.DB.Exec(r.Context(), `
			UPDATE users SET onboarding_status = 'validated',
			  role = COALESCE(onboarding_role::user_role, role),
			  onboarding_role = NULL, updated_at = now()
			WHERE id = $1`, uid)
		if err == nil {
			// Recruitment link: a referral matching this new joiner's email is
			// onboarded now, so the bonus becomes due to the referrer.
			var refID *uuid.UUID
			var referrerID *uuid.UUID
			var candidate string
			var bonus float64
			if err := h.DB.QueryRow(r.Context(), `
				UPDATE job_referrals SET status = 'onboarded',
				  bonus_status = CASE WHEN bonus_status = 'paid' THEN 'paid' ELSE 'due' END,
				  decided_by = $3, decided_at = now(), updated_at = now()
				WHERE workspace_id = client_workspace_id($1)
				  AND lower(candidate_email) = lower((SELECT email FROM users WHERE id = $2))
				  AND status NOT IN ('onboarded','rejected')
				RETURNING id, referrer_id, candidate_name, referral_bonus`, p.OrgID, uid, p.UserID).
				Scan(&refID, &referrerID, &candidate, &bonus); err == nil && refID != nil && referrerID != nil {
				_, _ = h.DB.Exec(r.Context(), `
					INSERT INTO notifications(org_id, user_id, kind, title, body, link)
					VALUES ($1, $2, 'approval', 'Referral onboarded — bonus due!',
					        $3 || ' completed onboarding through your referral. Your referral bonus of ' || $4 || ' is now due for payout.', '/referrals')`,
					p.OrgID, *referrerID, candidate, fmt.Sprintf("%.0f", bonus))
			}
		}
	} else {
		_, err = h.DB.Exec(r.Context(), `UPDATE users SET onboarding_status = 'rejected', updated_at = now() WHERE id = $1`, uid)
	}
	if err != nil {
		services.Error(w, r, err)
		return
	}
	msg := "Your onboarding registration was validated. Welcome aboard — your access is now fully active."
	if req.Action == "reject" {
		msg = "Your onboarding registration was returned: " + strings.TrimSpace(req.Comment)
	}
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications(org_id, user_id, kind, title, body, link)
		VALUES ($1, $2, 'approval', $3, $4, '/onboarding')`,
		p.OrgID, uid, map[bool]string{true: "Onboarding validated", false: "Onboarding returned"}[req.Action == "validate"], msg)
	services.JSON(w, http.StatusOK, map[string]any{"status": newStatus})
}
