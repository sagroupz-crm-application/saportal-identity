// Package handler — recruitment.go: requisitions and employee referrals.
// A manager raises a candidate requirement; MD approves; HR writes the JD
// and publishes the opening; employees refer candidates. When a referred
// candidate completes onboarding validation, the referral bonus becomes due.
package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"identity/services"
)

const referralPolicyKey = "referral_policy"
const referralResumeMaxMB = 5.0

// ---------------- requisitions ----------------

type requisition struct {
	ID           uuid.UUID `json:"id"`
	Title        string    `json:"title"`
	DivisionID   *uuid.UUID `json:"division_id"`
	DivisionName string    `json:"division_name"`
	Positions    int       `json:"positions"`
	EmploymentType string `json:"employment_type"`
	MinExpYears  int       `json:"min_experience_years"`
	Location     string    `json:"location"`
	Skills       []string  `json:"skills"`
	Summary      string    `json:"summary"`
	Status       string    `json:"status"`
	JD           string    `json:"jd"`
	Published    bool      `json:"published"`
	MDComment    string    `json:"md_comment"`
	CreatedBy    uuid.UUID `json:"created_by"`
	CreatorName  string    `json:"creator_name"`
	ReferralCount int      `json:"referral_count"`
	CreatedAt    string    `json:"created_at"`
}

var requisitionSelect = `
	SELECT r.id, r.title, r.division_id, COALESCE(o.name,''), r.positions, r.employment_type,
	       r.min_experience_years, r.location, r.skills, r.summary, r.status, r.jd, r.published,
	       r.md_comment, r.created_by, u.name,
	       (SELECT count(*) FROM job_referrals jr WHERE jr.requisition_id = r.id),
	       r.created_at::text
	FROM job_requisitions r
	LEFT JOIN organizations o ON o.id = r.division_id
	JOIN users u ON u.id = r.created_by`

func scanRequisition(s interface{ Scan(dest ...any) error }) (requisition, error) {
	var rq requisition
	var divisionID *uuid.UUID
	var skills []string
	err := s.Scan(&rq.ID, &rq.Title, &divisionID, &rq.DivisionName, &rq.Positions, &rq.EmploymentType,
		&rq.MinExpYears, &rq.Location, &skills, &rq.Summary, &rq.Status, &rq.JD, &rq.Published,
		&rq.MDComment, &rq.CreatedBy, &rq.CreatorName, &rq.ReferralCount, &rq.CreatedAt)
	rq.DivisionID = divisionID
	rq.Skills = skills
	return rq, err
}

// CreateRequisition lets a manager raise a candidate requirement.
func (h *Handler) CreateRequisition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		Title          string   `json:"title"`
		DivisionID     *uuid.UUID `json:"division_id"`
		Positions      int      `json:"positions"`
		EmploymentType string   `json:"employment_type"`
		MinExpYears    int      `json:"min_experience_years"`
		Location       string   `json:"location"`
		Skills         []string `json:"skills"`
		Summary        string   `json:"summary"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		services.Error(w, r, services.BadRequest("title is required"))
		return
	}
	if req.Positions < 1 {
		req.Positions = 1
	}
	if req.EmploymentType == "" {
		req.EmploymentType = "full_time"
	}
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `
		INSERT INTO job_requisitions (workspace_id, org_id, title, division_id, positions, employment_type,
			min_experience_years, location, skills, summary, created_by)
		VALUES (client_workspace_id($1), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
		p.OrgID, strings.TrimSpace(req.Title), req.DivisionID, req.Positions, req.EmploymentType,
		req.MinExpYears, strings.TrimSpace(req.Location), req.Skills, strings.TrimSpace(req.Summary), p.UserID).Scan(&id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	// Notify MDs for approval.
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications(org_id, user_id, kind, title, body, link)
		SELECT $1, u.id, 'approval', 'Candidate requirement needs MD approval: ' || $2,
		       $3 || ' raised a requirement for ' || $4 || ' position(s). Please approve or reject.',
		       '/referrals?tab=requirements'
		FROM users u
		WHERE u.is_active AND u.workspace_id = client_workspace_id($1)
		  AND u.role::text IN ('md','super_admin') AND u.id <> $5`,
		p.OrgID, strings.TrimSpace(req.Title), displayNameOf(p), fmt.Sprint(req.Positions), p.UserID)
	services.JSON(w, http.StatusCreated, map[string]any{"id": id})
}

func displayNameOf(p services.Principal) string {
	if p.Email == "" {
		return "A manager"
	}
	return p.Email
}

// ListRequisitions returns the caller's requisitions, or all of them for
// HR / MD / super admin (?all=1).
func (h *Handler) ListRequisitions(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	all := r.URL.Query().Get("all") == "1" && (p.Role == services.RoleSuperAdmin || p.Role == services.RoleHRAdmin || p.Role == services.RoleMD)
	sql := requisitionSelect + ` WHERE r.workspace_id = client_workspace_id($1)`
	var args []any
	if !all {
		sql += ` AND r.created_by = $2`
		args = []any{p.OrgID, p.UserID}
	} else {
		args = []any{p.OrgID}
	}
	sql += ` ORDER BY r.created_at DESC`
	rows, err := h.DB.Query(r.Context(), sql, args...)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []requisition{}
	for rows.Next() {
		rq, err := scanRequisition(rows)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, rq)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// DecideRequisition is the MD approve/reject step.
func (h *Handler) DecideRequisition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var req struct {
		Action  string `json:"action"` // approve | reject
		Comment string `json:"comment"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Action != "approve" && req.Action != "reject" {
		services.Error(w, r, services.BadRequest("action must be approve or reject"))
		return
	}
	newStatus := map[string]string{"approve": "approved", "reject": "rejected"}[req.Action]
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE job_requisitions SET status = $2, md_decided_by = $3, md_decided_at = now(), md_comment = $4, updated_at = now()
		WHERE id = $1 AND workspace_id = client_workspace_id($5) AND status = 'pending_md'`,
		id, newStatus, p.UserID, req.Comment, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("requirement not found or already decided"))
		return
	}
	var creator uuid.UUID
	var title string
	_ = h.DB.QueryRow(r.Context(), `SELECT created_by, title FROM job_requisitions WHERE id = $1`, id).Scan(&creator, &title)
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications(org_id, user_id, kind, title, body, link)
		VALUES ($1, $2, 'approval', $3, $4, '/referrals?tab=requirements')`,
		p.OrgID, creator,
		map[bool]string{true: "Requirement approved", false: "Requirement rejected"}[req.Action == "approve"]+": "+title,
		func() string {
			if req.Action == "approve" {
				return "MD approved your candidate requirement. HR can now add the JD and publish it."
			}
			return "MD returned your requirement: " + strings.TrimSpace(req.Comment)
		}())
	services.JSON(w, http.StatusOK, map[string]any{"status": newStatus})
}

// UpdateRequisition lets HR edit the JD and publish an approved opening.
func (h *Handler) UpdateRequisition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var req struct {
		JD        *string `json:"jd"`
		Published *bool   `json:"published"`
		Title     *string `json:"title"`
		Location  *string `json:"location"`
		Skills    []string `json:"skills"`
		Status    *string `json:"status"` // open | filled | closed
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Status != nil {
		switch *req.Status {
		case "open", "filled", "closed":
		default:
			services.Error(w, r, services.BadRequest("status must be open, filled or closed"))
			return
		}
	}
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE job_requisitions SET
		  jd = COALESCE($2, jd),
		  title = COALESCE(NULLIF($3,''), title),
		  location = COALESCE($4, location),
		  skills = COALESCE($5::text[], skills),
		  status = COALESCE($6::text, status),
		  updated_at = now()
		WHERE id = $1 AND workspace_id = client_workspace_id($7)`,
		id, req.JD, req.Title, req.Location, req.Skills, req.Status, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("requirement not found"))
		return
	}
	if req.Published != nil && *req.Published {
		ptag, err := h.DB.Exec(r.Context(), `
			UPDATE job_requisitions SET published = true,
			  status = CASE WHEN status = 'approved' THEN 'open' ELSE status END, updated_at = now()
			WHERE id = $1 AND workspace_id = client_workspace_id($2)
			  AND published = false AND status IN ('approved','open')`,
			id, p.OrgID)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		if ptag.RowsAffected() == 0 {
			services.Error(w, r, services.BadRequest("only an approved requirement can be published"))
			return
		}
	}
	services.JSON(w, http.StatusOK, map[string]any{"updated": true})
}

// ListJobOpenings returns published, approved openings every employee can see.
func (h *Handler) ListJobOpenings(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), requisitionSelect+`
		WHERE r.workspace_id = client_workspace_id($1) AND r.published AND r.status = 'open'
		ORDER BY r.created_at DESC`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []requisition{}
	for rows.Next() {
		rq, err := scanRequisition(rows)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, rq)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// ---------------- referrals ----------------

type referralPolicy struct {
	BonusAmount float64 `json:"bonus_amount"`
	Currency    string  `json:"currency"`
}

func (h *Handler) loadReferralPolicy(ctx context.Context, orgID uuid.UUID) referralPolicy {
	pol := referralPolicy{BonusAmount: 10000, Currency: "INR"}
	var raw string
	err := h.DB.QueryRow(ctx, `SELECT value::text FROM org_settings WHERE org_id = $1 AND key = $2`, orgID, referralPolicyKey).Scan(&raw)
	if err != nil || raw == "" {
		return pol
	}
	var stored referralPolicy
	if json.Unmarshal([]byte(raw), &stored) == nil {
		if stored.BonusAmount >= 0 {
			pol.BonusAmount = stored.BonusAmount
		}
		if stored.Currency != "" {
			pol.Currency = stored.Currency
		}
	}
	return pol
}

// GetReferralPolicy exposes the bonus policy to any employee (they see it on
// the openings page) — amounts are not sensitive.
func (h *Handler) GetReferralPolicy(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	services.JSON(w, http.StatusOK, map[string]any{"data": h.loadReferralPolicy(r.Context(), p.OrgID)})
}

// PutReferralPolicy configures the referral bonus.
func (h *Handler) PutReferralPolicy(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var pol referralPolicy
	if err := services.Decode(r, &pol); err != nil {
		services.Error(w, r, err)
		return
	}
	if pol.BonusAmount < 0 || pol.BonusAmount > 10000000 {
		services.Error(w, r, services.BadRequest("bonus amount must be between 0 and 10,000,000"))
		return
	}
	if pol.Currency == "" {
		pol.Currency = "INR"
	}
	raw, _ := json.Marshal(pol)
	if _, err := h.DB.Exec(r.Context(), `
		INSERT INTO org_settings (org_id, key, value, updated_by) VALUES ($1,$2,$3,$4)
		ON CONFLICT (org_id, key) DO UPDATE SET value = $3, updated_at = now(), updated_by = $4`,
		p.OrgID, referralPolicyKey, string(raw), p.UserID); err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": pol})
}

// SignReferralResume returns a pre-signed PUT URL for a referral resume.
func (h *Handler) SignReferralResume(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if h.Blob == nil {
		services.Error(w, r, services.BadRequest("document storage is not configured"))
		return
	}
	var req struct {
		RequisitionID uuid.UUID `json:"requisition_id"`
		Filename      string    `json:"filename"`
		ContentType   string    `json:"content_type"`
		SizeBytes     int64     `json:"size_bytes"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	var open bool
	if err := h.DB.QueryRow(r.Context(), `
		SELECT published AND status = 'open' FROM job_requisitions
		WHERE id = $1 AND workspace_id = client_workspace_id($2)`, req.RequisitionID, p.OrgID).Scan(&open); err != nil || !open {
		services.Error(w, r, services.BadRequest("this opening is not accepting referrals"))
		return
	}
	if req.SizeBytes <= 0 || float64(req.SizeBytes) > referralResumeMaxMB*1024*1024 {
		services.Error(w, r, services.BadRequest(fmt.Sprintf("resume must be under %.0f MB", referralResumeMaxMB)))
		return
	}
	safe := strings.Map(func(c rune) rune {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			return c
		}
		return '_'
	}, req.Filename)
	key := fmt.Sprintf("referrals/%s/%s/%s-%s", p.OrgID, req.RequisitionID, uuid.NewString()[:8], safe)
	url, err := h.Blob.UploadURL(r.Context(), key, req.ContentType)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"upload_url": url, "file_key": key, "file_name": safe})
}

// CreateReferral lets an employee refer a candidate against a published opening.
func (h *Handler) CreateReferral(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		RequisitionID   uuid.UUID `json:"requisition_id"`
		CandidateName   string    `json:"candidate_name"`
		CandidateEmail  string    `json:"candidate_email"`
		CandidatePhone  string    `json:"candidate_phone"`
		CurrentCompany  string    `json:"current_company"`
		Relation        string    `json:"relation"`
		NoticePeriodDays *int     `json:"notice_period_days"`
		ResumeFileKey   string    `json:"resume_file_key"`
		ResumeFileName  string    `json:"resume_file_name"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if strings.TrimSpace(req.CandidateName) == "" || strings.TrimSpace(req.CandidateEmail) == "" {
		services.Error(w, r, services.BadRequest("candidate name and email are required"))
		return
	}
	var open bool
	if err := h.DB.QueryRow(r.Context(), `
		SELECT published AND status = 'open' FROM job_requisitions
		WHERE id = $1 AND workspace_id = client_workspace_id($2)`, req.RequisitionID, p.OrgID).Scan(&open); err != nil || !open {
		services.Error(w, r, services.BadRequest("this opening is not accepting referrals"))
		return
	}
	pol := h.loadReferralPolicy(r.Context(), p.OrgID)
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `
		INSERT INTO job_referrals (workspace_id, org_id, requisition_id, referrer_id,
			candidate_name, candidate_email, candidate_phone, current_company, relation,
			notice_period_days, resume_file_key, resume_file_name, referral_bonus)
		VALUES (client_workspace_id($1), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id`,
		p.OrgID, req.RequisitionID, p.UserID, strings.TrimSpace(req.CandidateName), strings.TrimSpace(req.CandidateEmail),
		strings.TrimSpace(req.CandidatePhone), strings.TrimSpace(req.CurrentCompany), strings.TrimSpace(req.Relation),
		req.NoticePeriodDays, req.ResumeFileKey, req.ResumeFileName, pol.BonusAmount).Scan(&id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications(org_id, user_id, kind, title, body, link)
		SELECT $1, u.id, 'approval', 'New referral: ' || $2,
		       $3 || ' referred ' || $2 || ' for ' || r.title || '. Resume and details are in the referrals tracker.',
		       '/referrals?tab=requirements'
		FROM users u, job_requisitions r
		WHERE r.id = $4 AND u.is_active AND u.workspace_id = client_workspace_id($1)
		  AND u.role::text IN ('super_admin','hr_admin') AND u.id <> $5`,
		p.OrgID, strings.TrimSpace(req.CandidateName), displayNameOf(p), req.RequisitionID, p.UserID)
	services.JSON(w, http.StatusCreated, map[string]any{"id": id, "referral_bonus": pol.BonusAmount})
}

type referral struct {
	ID             uuid.UUID `json:"id"`
	RequisitionID  uuid.UUID `json:"requisition_id"`
	JobTitle       string    `json:"job_title"`
	ReferrerID     uuid.UUID `json:"referrer_id"`
	ReferrerName   string    `json:"referrer_name"`
	CandidateName  string    `json:"candidate_name"`
	CandidateEmail string    `json:"candidate_email"`
	CandidatePhone string    `json:"candidate_phone"`
	CurrentCompany string    `json:"current_company"`
	Relation       string    `json:"relation"`
	NoticePeriodDays *int    `json:"notice_period_days"`
	ResumeFileKey  string    `json:"resume_file_key"`
	ResumeFileName string    `json:"resume_file_name"`
	Status         string    `json:"status"`
	HRNote         string    `json:"hr_note"`
	ReferralBonus  float64   `json:"referral_bonus"`
	BonusStatus    string    `json:"bonus_status"`
	OfferFileKey   string    `json:"offer_file_key"`
	OfferFileName  string    `json:"offer_file_name"`
	OfferGeneratedAt string          `json:"offer_generated_at"`
	OfferDetails     json.RawMessage `json:"offer_details"`
	RegistrationStatus string        `json:"registration_status"`
	CreatedAt      string    `json:"created_at"`
}

var referralSelect = `
	SELECT fr.id, fr.requisition_id, r.title, fr.referrer_id, u.name, fr.candidate_name,
	       fr.candidate_email, fr.candidate_phone, fr.current_company, fr.relation,
	       fr.notice_period_days, fr.resume_file_key, fr.resume_file_name, fr.status, fr.hr_note,
	       fr.referral_bonus, fr.bonus_status,
	       COALESCE(fr.offer_file_key,''), COALESCE(fr.offer_file_name,''), COALESCE(fr.offer_generated_at::text,''),
	       fr.offer_details,
	       CASE
	         WHEN EXISTS(SELECT 1 FROM users cu WHERE cu.workspace_id = fr.workspace_id
	               AND lower(cu.email) = lower(fr.candidate_email)
	               AND cu.onboarding_status IN ('pending','submitted','validated')) THEN 'registered'
	         WHEN fr.invite_token IS NULL THEN 'none'
	         WHEN fr.invite_used_at IS NOT NULL THEN 'registered'
	         WHEN fr.invite_expires_at IS NOT NULL AND fr.invite_expires_at <= now() THEN 'expired'
	         ELSE 'invited'
	       END,
	       fr.created_at::text
	FROM job_referrals fr
	JOIN job_requisitions r ON r.id = fr.requisition_id
	JOIN users u ON u.id = fr.referrer_id`

func referralFrom(s interface{ Scan(dest ...any) error }) (referral, error) {
	var rf referral
	err := s.Scan(&rf.ID, &rf.RequisitionID, &rf.JobTitle, &rf.ReferrerID, &rf.ReferrerName, &rf.CandidateName,
		&rf.CandidateEmail, &rf.CandidatePhone, &rf.CurrentCompany, &rf.Relation, &rf.NoticePeriodDays,
		&rf.ResumeFileKey, &rf.ResumeFileName, &rf.Status, &rf.HRNote, &rf.ReferralBonus, &rf.BonusStatus,
		&rf.OfferFileKey, &rf.OfferFileName, &rf.OfferGeneratedAt, &rf.OfferDetails, &rf.RegistrationStatus, &rf.CreatedAt)
	return rf, err
}

// ListReferrals: default is the caller's own referrals; ?all=1 for HR/MD/manager.
func (h *Handler) ListReferrals(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	all := r.URL.Query().Get("all") == "1" && (p.Role == services.RoleSuperAdmin || p.Role == services.RoleHRAdmin || p.Role == services.RoleMD || p.Role == services.RoleManager)
	sql := referralSelect + `
		WHERE fr.workspace_id = client_workspace_id($1)`
	var args []any
	if !all {
		sql += ` AND fr.referrer_id = $2`
		args = []any{p.OrgID, p.UserID}
	} else {
		args = []any{p.OrgID}
	}
	status := r.URL.Query().Get("status")
	if status != "" {
		sql += ` AND fr.status = ` + fmt.Sprintf("$%d", len(args)+1)
		args = append(args, status)
	}
	sql += ` ORDER BY fr.created_at DESC`
	rows, err := h.DB.Query(r.Context(), sql, args...)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []referral{}
	for rows.Next() {
		rf, err := referralFrom(rows)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, rf)
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

// UpdateReferralStatus moves a referral along the pipeline. 'onboarded'
// makes the bonus due; 'rejected' closes it.
func (h *Handler) UpdateReferralStatus(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var req struct {
		Status string `json:"status"`
		HRNote string `json:"hr_note"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	allowed := map[string]bool{"screening": true, "shortlisted": true, "interviewing": true, "selected": true, "onboarded": true, "rejected": true, "submitted": true}
	if !allowed[req.Status] {
		services.Error(w, r, services.BadRequest("invalid status"))
		return
	}
	bonusExpr := "bonus_status"
	if req.Status == "onboarded" {
		bonusExpr = "CASE WHEN bonus_status = 'paid' THEN 'paid' ELSE 'due' END"
	}
	if req.Status == "rejected" {
		bonusExpr = "'none'"
	}
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE job_referrals SET status = $2, hr_note = COALESCE(NULLIF($3,''), hr_note), bonus_status = `+bonusExpr+`,
		  decided_by = $4, decided_at = now(), updated_at = now()
		WHERE id = $1 AND workspace_id = client_workspace_id($5) AND status <> 'onboarded'`,
		id, req.Status, req.HRNote, p.UserID, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("referral not found or already onboarded"))
		return
	}
	var referrer uuid.UUID
	var candidate, jobTitle string
	var bonus float64
	var bonusStatus string
	_ = h.DB.QueryRow(r.Context(), `
		SELECT referrer_id, candidate_name, bonus_status,
		       (SELECT title FROM job_requisitions WHERE id = job_referrals.requisition_id), referral_bonus
		FROM job_referrals WHERE id = $1`, id).Scan(&referrer, &candidate, &bonusStatus, &jobTitle, &bonus)
	title := "Referral update: " + candidate
	body := fmt.Sprintf("Status is now %s for your referral %s (%s).", req.Status, candidate, jobTitle)
	if req.Status == "onboarded" && bonusStatus == "due" {
		title = "Referral onboarded — bonus due!"
		body = fmt.Sprintf("%s joined through your referral for %s. Your referral bonus of %.0f is now due for payout.", candidate, jobTitle, bonus)
	}
	if req.Status == "rejected" {
		title = "Referral closed: " + candidate
		body = fmt.Sprintf("Your referral %s for %s was not taken forward. %s", candidate, jobTitle, strings.TrimSpace(req.HRNote))
	}
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications(org_id, user_id, kind, title, body, link)
		VALUES ($1, $2, 'approval', $3, $4, '/referrals')`, p.OrgID, referrer, title, body)
	services.JSON(w, http.StatusOK, map[string]any{"status": req.Status, "bonus_status": bonusStatus})
}

// MarkReferralBonusPaid marks a due bonus as paid (finance/HR).
func (h *Handler) MarkReferralBonusPaid(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE job_referrals SET bonus_status = 'paid', updated_at = now()
		WHERE id = $1 AND workspace_id = client_workspace_id($2) AND bonus_status = 'due'`, id, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("no due bonus found for this referral"))
		return
	}
	var referrer uuid.UUID
	var candidate string
	var bonus float64
	_ = h.DB.QueryRow(r.Context(), `SELECT referrer_id, candidate_name, referral_bonus FROM job_referrals WHERE id = $1`, id).Scan(&referrer, &candidate, &bonus)
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications(org_id, user_id, kind, title, body, link)
		VALUES ($1, $2, 'approval', 'Referral bonus paid',
		        'Your referral bonus of ' || $3 || ' for ' || $4 || ' has been paid. Thank you for referring!', '/referrals')`,
		p.OrgID, referrer, fmt.Sprintf("%.0f", bonus), candidate)
	services.JSON(w, http.StatusOK, map[string]any{"bonus_status": "paid"})
}
