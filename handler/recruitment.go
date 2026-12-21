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
	"time"

	"github.com/google/uuid"

	"identity/services"
)

const referralPolicyKey = "referral_policy"
const referralResumeMaxMB = 5.0

// ---------------- requisitions ----------------

type requisition struct {
	ID             uuid.UUID  `json:"id"`
	Title          string     `json:"title"`
	DivisionID     *uuid.UUID `json:"division_id"`
	DivisionName   string     `json:"division_name"`
	Positions      int        `json:"positions"`
	EmploymentType string     `json:"employment_type"`
	MinExpYears    int        `json:"min_experience_years"`
	Location       string     `json:"location"`
	Skills         []string   `json:"skills"`
	Summary        string     `json:"summary"`
	Status         string     `json:"status"`
	JD             string     `json:"jd"`
	Published      bool       `json:"published"`
	MDComment      string     `json:"md_comment"`
	RecruiterID    *uuid.UUID `json:"recruiter_id"`
	RecruiterName  string     `json:"recruiter_name"`
	AssignedAt     string     `json:"assigned_at"`
	TargetHireDate string     `json:"target_hire_date"`
	SLADays        int        `json:"sla_days"`
	Priority       string     `json:"priority"`
	TargetRoleID   *uuid.UUID `json:"target_role_id"`
	TargetRoleName string     `json:"target_role_name"`
	CreatedBy      uuid.UUID  `json:"created_by"`
	CreatorName    string     `json:"creator_name"`
	ReferralCount  int        `json:"referral_count"`
	OnboardedCount int        `json:"onboarded_count"`
	CreatedAt      string     `json:"created_at"`
}

var requisitionSelect = `
	SELECT r.id, r.title, r.division_id, COALESCE(o.name,''), r.positions, r.employment_type,
	       r.min_experience_years, r.location, r.skills, r.summary, r.status, r.jd, r.published,
	       r.md_comment, r.recruiter_id, COALESCE(rec.name,''), COALESCE(r.assigned_at::text,''),
	       COALESCE(r.target_hire_date::text,''), COALESCE(r.sla_days, 21), COALESCE(r.priority, 'normal'),
	       r.target_role_id, COALESCE(tr.name,''),
	       r.created_by, u.name,
	       (SELECT count(*) FROM job_referrals jr WHERE jr.requisition_id = r.id),
	       (SELECT count(*) FROM job_referrals jr WHERE jr.requisition_id = r.id AND jr.status = 'onboarded'),
	       r.created_at::text
	FROM job_requisitions r
	LEFT JOIN organizations o ON o.id = r.division_id
	LEFT JOIN users rec ON rec.id = r.recruiter_id
	LEFT JOIN roles tr ON tr.id = r.target_role_id
	JOIN users u ON u.id = r.created_by`

func scanRequisition(s interface{ Scan(dest ...any) error }) (requisition, error) {
	var rq requisition
	var divisionID, recruiterID, targetRoleID *uuid.UUID
	var skills []string
	err := s.Scan(&rq.ID, &rq.Title, &divisionID, &rq.DivisionName, &rq.Positions, &rq.EmploymentType,
		&rq.MinExpYears, &rq.Location, &skills, &rq.Summary, &rq.Status, &rq.JD, &rq.Published,
		&rq.MDComment, &recruiterID, &rq.RecruiterName, &rq.AssignedAt,
		&rq.TargetHireDate, &rq.SLADays, &rq.Priority, &targetRoleID, &rq.TargetRoleName,
		&rq.CreatedBy, &rq.CreatorName, &rq.ReferralCount, &rq.OnboardedCount, &rq.CreatedAt)
	rq.DivisionID = divisionID
	rq.RecruiterID = recruiterID
	rq.TargetRoleID = targetRoleID
	rq.Skills = skills
	return rq, err
}

// ListRecruiters returns eligible HR Recruiters and non-super-admin workspace roles
// so hiring managers, MDs, and HR can assign recruiters and target onboarding roles.
func (h *Handler) ListRecruiters(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `
		SELECT u.id, u.name, COALESCE(u.email::text,''), u.role::text,
		       (SELECT count(*) FROM job_requisitions jr
		        WHERE jr.recruiter_id = u.id AND jr.status IN ('pending_md','approved','open')) AS active_jobs
		FROM users u
		LEFT JOIN roles ro ON ro.id = u.role_id
		WHERE u.workspace_id = client_workspace_id($1) AND u.is_active
		  AND (u.role::text IN ('hr_admin','super_admin') OR ro.base_role::text IN ('hr_admin','super_admin'))
		ORDER BY CASE WHEN u.role::text = 'hr_admin' THEN 0 ELSE 1 END, active_jobs ASC, u.name ASC`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	recruiters := []map[string]any{}
	for rows.Next() {
		var id uuid.UUID
		var name, email, role string
		var activeJobs int
		if err := rows.Scan(&id, &name, &email, &role, &activeJobs); err != nil {
			services.Error(w, r, err)
			return
		}
		recruiters = append(recruiters, map[string]any{
			"id": id, "name": name, "email": email, "role": role, "active_jobs": activeJobs,
		})
	}
	rrows, err := h.DB.Query(r.Context(), `
		SELECT id, name, base_role::text FROM roles
		WHERE workspace_id = client_workspace_id($1) AND base_role <> 'super_admin'
		ORDER BY name ASC`, p.OrgID)
	roles := []map[string]any{}
	if err == nil {
		defer rrows.Close()
		for rrows.Next() {
			var rid uuid.UUID
			var rname, base string
			if rrows.Scan(&rid, &rname, &base) == nil {
				roles = append(roles, map[string]any{"id": rid, "name": rname, "base_role": base})
			}
		}
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": recruiters, "roles": roles})
}

func (h *Handler) pickDefaultRecruiter(ctx context.Context, orgID uuid.UUID) *uuid.UUID {
	var recID uuid.UUID
	err := h.DB.QueryRow(ctx, `
		SELECT u.id FROM users u
		LEFT JOIN roles ro ON ro.id = u.role_id
		WHERE u.workspace_id = client_workspace_id($1) AND u.is_active
		  AND (u.role::text IN ('hr_admin','super_admin') OR ro.base_role::text IN ('hr_admin','super_admin'))
		ORDER BY CASE WHEN u.role::text = 'hr_admin' OR ro.base_role::text = 'hr_admin' THEN 0 ELSE 1 END,
		         (SELECT count(*) FROM job_requisitions jr WHERE jr.recruiter_id = u.id AND jr.status IN ('pending_md','approved','open')) ASC,
		         u.created_at ASC
		LIMIT 1`, orgID).Scan(&recID)
	if err != nil || recID == uuid.Nil {
		return nil
	}
	return &recID
}

// CreateRequisition lets a manager/HR/MD raise a candidate requirement and automatically
// assigns an HR Recruiter and hiring SLA timeline if not explicitly chosen.
func (h *Handler) CreateRequisition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		Title          string     `json:"title"`
		DivisionID     *uuid.UUID `json:"division_id"`
		Positions      int        `json:"positions"`
		EmploymentType string     `json:"employment_type"`
		MinExpYears    int        `json:"min_experience_years"`
		Location       string     `json:"location"`
		Skills         []string   `json:"skills"`
		Summary        string     `json:"summary"`
		RecruiterID    *uuid.UUID `json:"recruiter_id"`
		TargetHireDate string     `json:"target_hire_date"`
		SLADays        *int       `json:"sla_days"`
		Priority       string     `json:"priority"`
		TargetRoleID   *uuid.UUID `json:"target_role_id"`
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
	slaDays := 21
	if req.SLADays != nil && *req.SLADays > 0 && *req.SLADays <= 365 {
		slaDays = *req.SLADays
	}
	priority := strings.ToLower(strings.TrimSpace(req.Priority))
	if priority == "" {
		priority = "normal"
	}
	switch priority {
	case "low", "normal", "high", "urgent":
	default:
		services.Error(w, r, services.BadRequest("priority must be low, normal, high or urgent"))
		return
	}
	targetHireDate := strings.TrimSpace(req.TargetHireDate)
	if targetHireDate == "" {
		targetHireDate = time.Now().AddDate(0, 0, slaDays).Format("2006-01-02")
	} else if _, err := time.Parse("2006-01-02", targetHireDate); err != nil {
		services.Error(w, r, services.BadRequest("target_hire_date must be YYYY-MM-DD"))
		return
	}
	recruiterID := req.RecruiterID
	if recruiterID != nil {
		var validRec bool
		_ = h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND workspace_id=client_workspace_id($2) AND is_active)`,
			*recruiterID, p.OrgID).Scan(&validRec)
		if !validRec {
			services.Error(w, r, services.BadRequest("recruiter_id must reference an active user in your workspace"))
			return
		}
	} else {
		recruiterID = h.pickDefaultRecruiter(r.Context(), p.OrgID)
	}
	if req.TargetRoleID != nil {
		var validRole bool
		_ = h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM roles WHERE id=$1 AND workspace_id=client_workspace_id($2) AND base_role<>'super_admin')`,
			*req.TargetRoleID, p.OrgID).Scan(&validRole)
		if !validRole {
			services.Error(w, r, services.BadRequest("target_role_id must reference a valid workspace role"))
			return
		}
	}
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `
		INSERT INTO job_requisitions (workspace_id, org_id, title, division_id, positions, employment_type,
			min_experience_years, location, skills, summary, recruiter_id, assigned_by, assigned_at,
			target_hire_date, sla_days, priority, target_role_id, created_by)
		VALUES (client_workspace_id($1), $1, $2, $3, $4, $5, $6, $7, $8, $9, $11,
			CASE WHEN $11::uuid IS NOT NULL THEN $10::uuid ELSE NULL END,
			CASE WHEN $11::uuid IS NOT NULL THEN now() ELSE NULL END,
			NULLIF($12,'')::date, $13, $14, $15, $10) RETURNING id`,
		p.OrgID, strings.TrimSpace(req.Title), req.DivisionID, req.Positions, req.EmploymentType,
		req.MinExpYears, strings.TrimSpace(req.Location), req.Skills, strings.TrimSpace(req.Summary), p.UserID,
		recruiterID, targetHireDate, slaDays, priority, req.TargetRoleID).Scan(&id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	// Notify MDs for approval.
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications(org_id, user_id, kind, title, body, link)
		SELECT $1, u.id, 'approval', 'Candidate requirement needs MD approval: ' || $2,
		       $3 || ' raised a requirement for ' || $4 || ' position(s) (Target hire: ' || $6 || '). Please approve or reject.',
		       '/referrals?tab=requirements'
		FROM users u
		WHERE u.is_active AND u.workspace_id = client_workspace_id($1)
		  AND u.role::text IN ('md','super_admin') AND u.id <> $5`,
		p.OrgID, strings.TrimSpace(req.Title), displayNameOf(p), fmt.Sprint(req.Positions), p.UserID, targetHireDate)
	if recruiterID != nil && *recruiterID != p.UserID {
		_, _ = h.DB.Exec(r.Context(), `
			INSERT INTO notifications(org_id, user_id, kind, title, body, link)
			VALUES ($1, $2, 'approval', $3, $4, '/referrals?tab=requirements')`,
			p.OrgID, *recruiterID,
			"New job assigned to you as HR Recruiter: "+strings.TrimSpace(req.Title),
			fmt.Sprintf("Target hire date: %s (%d-day SLA, %s priority). Pending MD approval.", targetHireDate, slaDays, priority))
	}
	services.JSON(w, http.StatusCreated, map[string]any{"id": id, "recruiter_id": recruiterID, "target_hire_date": targetHireDate})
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
		sql += ` AND (r.created_by = $2 OR r.recruiter_id = $2)`
		args = []any{p.OrgID, p.UserID}
	} else {
		args = []any{p.OrgID}
	}
	if rec := strings.TrimSpace(r.URL.Query().Get("recruiter_id")); rec != "" {
		if _, err := uuid.Parse(rec); err == nil {
			sql += fmt.Sprintf(` AND r.recruiter_id = $%d::uuid`, len(args)+1)
			args = append(args, rec)
		}
	}
	sql += ` ORDER BY CASE WHEN r.status = 'pending_md' THEN 0 WHEN r.status IN ('approved','open') THEN 1 ELSE 2 END, COALESCE(r.target_hire_date, CURRENT_DATE + 365) ASC, r.created_at DESC`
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

// DecideRequisition is the MD approve/reject step, optionally confirming or
// reassigning the HR Recruiter and target hire date.
func (h *Handler) DecideRequisition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var req struct {
		Action         string     `json:"action"` // approve | reject
		Comment        string     `json:"comment"`
		RecruiterID    *uuid.UUID `json:"recruiter_id"`
		TargetHireDate *string    `json:"target_hire_date"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Action != "approve" && req.Action != "reject" {
		services.Error(w, r, services.BadRequest("action must be approve or reject"))
		return
	}
	if req.Action == "approve" && req.RecruiterID == nil {
		// Ensure every approved requisition has an assigned HR Recruiter.
		var existingRec *uuid.UUID
		_ = h.DB.QueryRow(r.Context(), `SELECT recruiter_id FROM job_requisitions WHERE id=$1`, id).Scan(&existingRec)
		if existingRec == nil {
			req.RecruiterID = h.pickDefaultRecruiter(r.Context(), p.OrgID)
		}
	}
	newStatus := map[string]string{"approve": "approved", "reject": "rejected"}[req.Action]
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE job_requisitions SET
		  status = $2,
		  md_decided_by = $3,
		  md_decided_at = now(),
		  md_comment = $4,
		  recruiter_id = COALESCE($6, recruiter_id),
		  assigned_by = CASE WHEN $6::uuid IS NOT NULL THEN $3 ELSE assigned_by END,
		  assigned_at = CASE WHEN $6::uuid IS NOT NULL THEN now() ELSE assigned_at END,
		  target_hire_date = COALESCE(NULLIF($7,''), target_hire_date::text)::date,
		  updated_at = now()
		WHERE id = $1 AND workspace_id = client_workspace_id($5) AND status = 'pending_md'`,
		id, newStatus, p.UserID, req.Comment, p.OrgID, req.RecruiterID, derefDate(req.TargetHireDate))
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("requirement not found or already decided"))
		return
	}
	var creator uuid.UUID
	var recID *uuid.UUID
	var title, targetDate string
	_ = h.DB.QueryRow(r.Context(), `SELECT created_by, recruiter_id, title, COALESCE(target_hire_date::text,'') FROM job_requisitions WHERE id = $1`, id).
		Scan(&creator, &recID, &title, &targetDate)
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications(org_id, user_id, kind, title, body, link)
		VALUES ($1, $2, 'approval', $3, $4, '/referrals?tab=requirements')`,
		p.OrgID, creator,
		map[bool]string{true: "Requirement approved", false: "Requirement rejected"}[req.Action == "approve"]+": "+title,
		func() string {
			if req.Action == "approve" {
				return "MD approved your candidate requirement. Assigned HR Recruiter can now publish the JD and source/onboard candidates."
			}
			return "MD returned your requirement: " + strings.TrimSpace(req.Comment)
		}())
	if req.Action == "approve" {
		_, _ = h.DB.Exec(r.Context(), `
			INSERT INTO notifications(org_id, user_id, kind, title, body, link)
			SELECT $1, u.id, 'approval', 'MD approved job requirement: ' || $2,
			       'Ready for HR Recruiter JD publish & candidate sourcing (Target hire: ' || COALESCE(NULLIF($3,''),'on SLA') || ').',
			       '/referrals?tab=requirements'
			FROM users u
			LEFT JOIN roles ro ON ro.id = u.role_id
			WHERE u.is_active AND u.workspace_id = client_workspace_id($1)
			  AND (u.role::text = 'hr_admin' OR ro.base_role::text = 'hr_admin' OR ($4::uuid IS NOT NULL AND u.id = $4))
			  AND u.id <> $5`,
			p.OrgID, title, targetDate, recID, p.UserID)
	}
	services.JSON(w, http.StatusOK, map[string]any{"status": newStatus})
}

// UpdateRequisition lets HR/MD assign/reassign an HR Recruiter, edit hiring
// timeline/target role/JD, and publish an approved opening.
func (h *Handler) UpdateRequisition(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var req struct {
		JD             *string  `json:"jd"`
		Published      *bool    `json:"published"`
		Title          *string  `json:"title"`
		Location       *string  `json:"location"`
		Skills         []string `json:"skills"`
		Status         *string  `json:"status"` // open | filled | closed
		RecruiterID    *string  `json:"recruiter_id"`
		TargetHireDate *string  `json:"target_hire_date"`
		SLADays        *int     `json:"sla_days"`
		Priority       *string  `json:"priority"`
		TargetRoleID   *string  `json:"target_role_id"`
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
	if req.Priority != nil {
		switch strings.ToLower(strings.TrimSpace(*req.Priority)) {
		case "low", "normal", "high", "urgent":
		default:
			services.Error(w, r, services.BadRequest("priority must be low, normal, high or urgent"))
			return
		}
	}
	if req.TargetHireDate != nil && strings.TrimSpace(*req.TargetHireDate) != "" {
		if _, err := time.Parse("2006-01-02", strings.TrimSpace(*req.TargetHireDate)); err != nil {
			services.Error(w, r, services.BadRequest("target_hire_date must be YYYY-MM-DD"))
			return
		}
	}
	var prevRecruiter *uuid.UUID
	var currentTitle string
	_ = h.DB.QueryRow(r.Context(), `SELECT recruiter_id, title FROM job_requisitions WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID).
		Scan(&prevRecruiter, &currentTitle)

	var newRecruiter *uuid.UUID
	recruiterTouched := false
	if req.RecruiterID != nil {
		recruiterTouched = true
		trimmed := strings.TrimSpace(*req.RecruiterID)
		if trimmed != "" {
			parsed, err := uuid.Parse(trimmed)
			if err != nil {
				services.Error(w, r, services.BadRequest("recruiter_id must be a valid UUID"))
				return
			}
			var validRec bool
			_ = h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND workspace_id=client_workspace_id($2) AND is_active)`,
				parsed, p.OrgID).Scan(&validRec)
			if !validRec {
				services.Error(w, r, services.BadRequest("recruiter must be an active workspace user"))
				return
			}
			newRecruiter = &parsed
		}
	}
	var newRoleID *uuid.UUID
	roleTouched := false
	if req.TargetRoleID != nil {
		roleTouched = true
		trimmed := strings.TrimSpace(*req.TargetRoleID)
		if trimmed != "" {
			parsed, err := uuid.Parse(trimmed)
			if err != nil {
				services.Error(w, r, services.BadRequest("target_role_id must be a valid UUID"))
				return
			}
			newRoleID = &parsed
		}
	}

	tag, err := h.DB.Exec(r.Context(), `
		UPDATE job_requisitions SET
		  jd = COALESCE($2, jd),
		  title = COALESCE(NULLIF($3,''), title),
		  location = COALESCE($4, location),
		  skills = COALESCE($5::text[], skills),
		  status = COALESCE($6::text, status),
		  recruiter_id = CASE WHEN $8::boolean THEN $9::uuid ELSE recruiter_id END,
		  assigned_by = CASE WHEN $8::boolean AND $9::uuid IS NOT NULL THEN $10::uuid ELSE assigned_by END,
		  assigned_at = CASE WHEN $8::boolean AND $9::uuid IS NOT NULL THEN now() ELSE assigned_at END,
		  target_hire_date = CASE WHEN $11::text IS NULL THEN target_hire_date WHEN $11 = '' THEN NULL ELSE $11::date END,
		  sla_days = COALESCE($12, sla_days),
		  priority = COALESCE(lower(NULLIF($13,'')), priority),
		  target_role_id = CASE WHEN $14::boolean THEN $15::uuid ELSE target_role_id END,
		  updated_at = now()
		WHERE id = $1 AND workspace_id = client_workspace_id($7)`,
		id, req.JD, req.Title, req.Location, req.Skills, req.Status, p.OrgID,
		recruiterTouched, newRecruiter, p.UserID, req.TargetHireDate, req.SLADays, req.Priority,
		roleTouched, newRoleID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("requirement not found"))
		return
	}
	if recruiterTouched && newRecruiter != nil {
		// Cascade recruiter ownership to open candidate rows on this requisition without an owner.
		_, _ = h.DB.Exec(r.Context(), `
			UPDATE job_referrals SET recruiter_id = $2, updated_at = now()
			WHERE requisition_id = $1::uuid AND recruiter_id IS NULL AND status NOT IN ('onboarded','rejected')`,
			id, *newRecruiter)
		if (prevRecruiter == nil || *prevRecruiter != *newRecruiter) && *newRecruiter != p.UserID {
			_, _ = h.DB.Exec(r.Context(), `
				INSERT INTO notifications(org_id, user_id, kind, title, body, link)
				VALUES ($1, $2, 'approval', $3, $4, '/referrals?tab=requirements')`,
				p.OrgID, *newRecruiter, "Job assigned to you as HR Recruiter: "+currentTitle,
				"Please manage candidate sourcing, interviews, offer letters, and timeline-based onboarding.")
		}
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
	isHR := p.Role == services.RoleSuperAdmin || p.Role == services.RoleHRAdmin || p.Role == services.RoleMD
	var open bool
	if err := h.DB.QueryRow(r.Context(), `
		SELECT (published AND status = 'open') OR ($3::boolean AND status IN ('approved','open')) FROM job_requisitions
		WHERE id = $1 AND workspace_id = client_workspace_id($2)`, req.RequisitionID, p.OrgID, isHR).Scan(&open); err != nil || !open {
		services.Error(w, r, services.BadRequest("this opening is not accepting candidates"))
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

// CreateReferral lets an employee refer a candidate OR an HR Recruiter add a
// sourced candidate ('direct'|'portal'|'agency') with hiring/onboarding timeline dates.
func (h *Handler) CreateReferral(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		RequisitionID        uuid.UUID  `json:"requisition_id"`
		Source               string     `json:"source"` // referral | direct | portal | agency
		RecruiterID          *uuid.UUID `json:"recruiter_id"`
		CandidateName        string     `json:"candidate_name"`
		CandidateEmail       string     `json:"candidate_email"`
		CandidatePhone       string     `json:"candidate_phone"`
		CurrentCompany       string     `json:"current_company"`
		Relation             string     `json:"relation"`
		NoticePeriodDays     *int       `json:"notice_period_days"`
		ResumeFileKey        string     `json:"resume_file_key"`
		ResumeFileName       string     `json:"resume_file_name"`
		StageDueAt           string     `json:"stage_due_at"`
		JoiningDate          string     `json:"joining_date"`
		TargetOnboardingDate string     `json:"target_onboarding_date"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if strings.TrimSpace(req.CandidateName) == "" || strings.TrimSpace(req.CandidateEmail) == "" {
		services.Error(w, r, services.BadRequest("candidate name and email are required"))
		return
	}
	source := strings.ToLower(strings.TrimSpace(req.Source))
	if source == "" {
		source = "referral"
	}
	switch source {
	case "referral", "direct", "portal", "agency":
	default:
		services.Error(w, r, services.BadRequest("source must be referral, direct, portal or agency"))
		return
	}
	var reqStatus string
	var reqPublished bool
	var reqRecruiterID *uuid.UUID
	var reqTargetHireDate string
	if err := h.DB.QueryRow(r.Context(), `
		SELECT status, published, recruiter_id, COALESCE(target_hire_date::text,'')
		FROM job_requisitions WHERE id = $1 AND workspace_id = client_workspace_id($2)`,
		req.RequisitionID, p.OrgID).Scan(&reqStatus, &reqPublished, &reqRecruiterID, &reqTargetHireDate); err != nil {
		services.Error(w, r, services.NotFound("job requirement not found"))
		return
	}
	isHR := p.Role == services.RoleSuperAdmin || p.Role == services.RoleHRAdmin || p.Role == services.RoleMD ||
		(reqRecruiterID != nil && *reqRecruiterID == p.UserID)
	if source != "referral" {
		if !isHR {
			services.Error(w, r, services.Forbidden("only HR Recruiters or HR Admins can add non-referral candidates"))
			return
		}
		if reqStatus != "approved" && reqStatus != "open" {
			services.Error(w, r, services.BadRequest("job requirement must be approved or open before adding candidates"))
			return
		}
	} else {
		if !(reqPublished && reqStatus == "open") && !isHR {
			services.Error(w, r, services.BadRequest("this opening is not accepting referrals"))
			return
		}
	}
	recruiterID := req.RecruiterID
	if recruiterID == nil {
		recruiterID = reqRecruiterID
	}
	if recruiterID == nil {
		recruiterID = h.pickDefaultRecruiter(r.Context(), p.OrgID)
	}
	var referrerID *uuid.UUID
	bonusAmount := 0.0
	bonusStatus := "none"
	if source == "referral" {
		uid := p.UserID
		referrerID = &uid
		pol := h.loadReferralPolicy(r.Context(), p.OrgID)
		bonusAmount = pol.BonusAmount
		bonusStatus = "pending"
	}
	stageDue := strings.TrimSpace(req.StageDueAt)
	if stageDue == "" {
		stageDue = time.Now().AddDate(0, 0, 3).Format(time.RFC3339)
	} else if len(stageDue) == 10 {
		stageDue = stageDue + "T18:00:00Z"
	}
	joiningDate := strings.TrimSpace(req.JoiningDate)
	targetOnbDate := strings.TrimSpace(req.TargetOnboardingDate)
	if targetOnbDate == "" {
		if joiningDate != "" {
			targetOnbDate = joiningDate
		} else if reqTargetHireDate != "" {
			targetOnbDate = reqTargetHireDate
		}
	}

	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `
		INSERT INTO job_referrals (workspace_id, org_id, requisition_id, referrer_id, source, recruiter_id,
			candidate_name, candidate_email, candidate_phone, current_company, relation,
			notice_period_days, resume_file_key, resume_file_name, referral_bonus, bonus_status,
			stage_due_at, joining_date, target_onboarding_date)
		VALUES (client_workspace_id($1), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15,
			NULLIF($16,'')::timestamptz, NULLIF($17,'')::date, NULLIF($18,'')::date) RETURNING id`,
		p.OrgID, req.RequisitionID, referrerID, source, recruiterID,
		strings.TrimSpace(req.CandidateName), strings.TrimSpace(req.CandidateEmail),
		strings.TrimSpace(req.CandidatePhone), strings.TrimSpace(req.CurrentCompany), strings.TrimSpace(req.Relation),
		req.NoticePeriodDays, req.ResumeFileKey, req.ResumeFileName, bonusAmount, bonusStatus,
		stageDue, joiningDate, targetOnbDate).Scan(&id)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications(org_id, user_id, kind, title, body, link)
		SELECT $1, u.id, 'approval', 'New candidate (' || $6 || '): ' || $2,
		       $3 || ' added ' || $2 || ' for ' || r.title || '. Track timeline & stages in Recruitment.',
		       '/referrals'
		FROM users u, job_requisitions r
		WHERE r.id = $4 AND u.is_active AND u.workspace_id = client_workspace_id($1)
		  AND (u.role::text IN ('super_admin','hr_admin') OR ($7::uuid IS NOT NULL AND u.id = $7))
		  AND u.id <> $5`,
		p.OrgID, strings.TrimSpace(req.CandidateName), displayNameOf(p), req.RequisitionID, p.UserID, source, recruiterID)
	services.JSON(w, http.StatusCreated, map[string]any{"id": id, "referral_bonus": bonusAmount, "source": source, "recruiter_id": recruiterID})
}

type referral struct {
	ID                        uuid.UUID       `json:"id"`
	RequisitionID             uuid.UUID       `json:"requisition_id"`
	JobTitle                  string          `json:"job_title"`
	Source                    string          `json:"source"`
	ReferrerID                *uuid.UUID      `json:"referrer_id"`
	ReferrerName              string          `json:"referrer_name"`
	RecruiterID               *uuid.UUID      `json:"recruiter_id"`
	RecruiterName             string          `json:"recruiter_name"`
	CandidateName             string          `json:"candidate_name"`
	CandidateEmail            string          `json:"candidate_email"`
	CandidatePhone            string          `json:"candidate_phone"`
	CurrentCompany            string          `json:"current_company"`
	Relation                  string          `json:"relation"`
	NoticePeriodDays          *int            `json:"notice_period_days"`
	ResumeFileKey             string          `json:"resume_file_key"`
	ResumeFileName            string          `json:"resume_file_name"`
	Status                    string          `json:"status"`
	HRNote                    string          `json:"hr_note"`
	ReferralBonus             float64         `json:"referral_bonus"`
	BonusStatus               string          `json:"bonus_status"`
	StageDueAt                string          `json:"stage_due_at"`
	InterviewAt               string          `json:"interview_at"`
	JoiningDate               string          `json:"joining_date"`
	TargetOnboardingDate      string          `json:"target_onboarding_date"`
	RequisitionTargetHireDate string          `json:"requisition_target_hire_date"`
	InvitedUserID             *uuid.UUID      `json:"invited_user_id"`
	OnboardingStatus          string          `json:"onboarding_status"`
	OfferFileKey              string          `json:"offer_file_key"`
	OfferFileName             string          `json:"offer_file_name"`
	OfferGeneratedAt          string          `json:"offer_generated_at"`
	OfferDetails              json.RawMessage `json:"offer_details"`
	RegistrationStatus        string          `json:"registration_status"`
	CreatedAt                 string          `json:"created_at"`
}

var referralSelect = `
	SELECT fr.id, fr.requisition_id, r.title, COALESCE(fr.source, 'referral'),
	       fr.referrer_id, COALESCE(u.name, 'HR Direct'),
	       COALESCE(fr.recruiter_id, r.recruiter_id), COALESCE(rec.name, ''),
	       fr.candidate_name, fr.candidate_email, fr.candidate_phone, fr.current_company, fr.relation,
	       fr.notice_period_days, fr.resume_file_key, fr.resume_file_name, fr.status, fr.hr_note,
	       fr.referral_bonus, fr.bonus_status,
	       COALESCE(fr.stage_due_at::text,''), COALESCE(fr.interview_at::text,''),
	       COALESCE(fr.joining_date::text, fr.offer_details->>'joining_date', ''),
	       COALESCE(fr.target_onboarding_date::text, fr.joining_date::text, r.target_hire_date::text, ''),
	       COALESCE(r.target_hire_date::text,''),
	       COALESCE(fr.invited_user_id, cu.id), COALESCE(cu.onboarding_status, 'none'),
	       COALESCE(fr.offer_file_key,''), COALESCE(fr.offer_file_name,''), COALESCE(fr.offer_generated_at::text,''),
	       fr.offer_details,
	       CASE
	         WHEN cu.id IS NOT NULL AND cu.onboarding_status IN ('pending','submitted','rejected','validated') THEN 'registered'
	         WHEN fr.invite_token IS NULL THEN 'none'
	         WHEN fr.invite_used_at IS NOT NULL THEN 'registered'
	         WHEN fr.invite_expires_at IS NOT NULL AND fr.invite_expires_at <= now() THEN 'expired'
	         ELSE 'invited'
	       END,
	       fr.created_at::text
	FROM job_referrals fr
	JOIN job_requisitions r ON r.id = fr.requisition_id
	LEFT JOIN users u ON u.id = fr.referrer_id
	LEFT JOIN users rec ON rec.id = COALESCE(fr.recruiter_id, r.recruiter_id)
	LEFT JOIN LATERAL (
		SELECT u2.id, u2.onboarding_status
		FROM users u2
		WHERE u2.workspace_id = fr.workspace_id
		  AND (u2.id = fr.invited_user_id OR lower(u2.email) = lower(fr.candidate_email))
		ORDER BY CASE WHEN u2.id = fr.invited_user_id THEN 0 ELSE 1 END, u2.created_at DESC
		LIMIT 1
	) cu ON true`

func referralFrom(s interface{ Scan(dest ...any) error }) (referral, error) {
	var rf referral
	err := s.Scan(&rf.ID, &rf.RequisitionID, &rf.JobTitle, &rf.Source,
		&rf.ReferrerID, &rf.ReferrerName, &rf.RecruiterID, &rf.RecruiterName,
		&rf.CandidateName, &rf.CandidateEmail, &rf.CandidatePhone, &rf.CurrentCompany, &rf.Relation, &rf.NoticePeriodDays,
		&rf.ResumeFileKey, &rf.ResumeFileName, &rf.Status, &rf.HRNote, &rf.ReferralBonus, &rf.BonusStatus,
		&rf.StageDueAt, &rf.InterviewAt, &rf.JoiningDate, &rf.TargetOnboardingDate, &rf.RequisitionTargetHireDate,
		&rf.InvitedUserID, &rf.OnboardingStatus,
		&rf.OfferFileKey, &rf.OfferFileName, &rf.OfferGeneratedAt, &rf.OfferDetails, &rf.RegistrationStatus, &rf.CreatedAt)
	return rf, err
}

// ListReferrals: default is the caller's own referrals (or assigned recruiter candidates); ?all=1 for HR/MD/manager.
func (h *Handler) ListReferrals(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	all := r.URL.Query().Get("all") == "1" && (p.Role == services.RoleSuperAdmin || p.Role == services.RoleHRAdmin || p.Role == services.RoleMD || p.Role == services.RoleManager)
	sql := referralSelect + `
		WHERE fr.workspace_id = client_workspace_id($1)`
	var args []any
	if !all {
		sql += ` AND (fr.referrer_id = $2 OR COALESCE(fr.recruiter_id, r.recruiter_id) = $2)`
		args = []any{p.OrgID, p.UserID}
	} else {
		args = []any{p.OrgID}
	}
	status := r.URL.Query().Get("status")
	if status != "" {
		sql += ` AND fr.status = ` + fmt.Sprintf("$%d", len(args)+1)
		args = append(args, status)
	}
	if rec := strings.TrimSpace(r.URL.Query().Get("recruiter_id")); rec != "" {
		if _, err := uuid.Parse(rec); err == nil {
			sql += fmt.Sprintf(` AND COALESCE(fr.recruiter_id, r.recruiter_id) = $%d::uuid`, len(args)+1)
			args = append(args, rec)
		}
	}
	if reqID := strings.TrimSpace(r.URL.Query().Get("requisition_id")); reqID != "" {
		if _, err := uuid.Parse(reqID); err == nil {
			sql += fmt.Sprintf(` AND fr.requisition_id = $%d::uuid`, len(args)+1)
			args = append(args, reqID)
		}
	}
	sql += ` ORDER BY COALESCE(fr.target_onboarding_date, fr.joining_date, r.target_hire_date, CURRENT_DATE + 365) ASC, fr.created_at DESC`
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

// UpdateReferralStatus moves a candidate along the recruitment pipeline and
// updates recruiter ownership and timeline dates (stage SLA, interview, joining, onboarding due).
func (h *Handler) UpdateReferralStatus(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var req struct {
		Status               string  `json:"status"`
		HRNote               string  `json:"hr_note"`
		RecruiterID          *string `json:"recruiter_id"`
		StageDueAt           *string `json:"stage_due_at"`
		InterviewAt          *string `json:"interview_at"`
		JoiningDate          *string `json:"joining_date"`
		TargetOnboardingDate *string `json:"target_onboarding_date"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	var currentStatus string
	if err := h.DB.QueryRow(r.Context(), `SELECT status FROM job_referrals WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID).Scan(&currentStatus); err != nil {
		services.Error(w, r, services.NotFound("candidate not found"))
		return
	}
	if req.Status == "" {
		req.Status = currentStatus
	}
	allowed := map[string]bool{"screening": true, "shortlisted": true, "interviewing": true, "selected": true, "onboarded": true, "rejected": true, "submitted": true}
	if !allowed[req.Status] {
		services.Error(w, r, services.BadRequest("invalid status"))
		return
	}
	var recUUID *uuid.UUID
	recTouched := false
	if req.RecruiterID != nil {
		recTouched = true
		if trimmed := strings.TrimSpace(*req.RecruiterID); trimmed != "" {
			parsed, err := uuid.Parse(trimmed)
			if err != nil {
				services.Error(w, r, services.BadRequest("recruiter_id must be a valid UUID"))
				return
			}
			recUUID = &parsed
		}
	}
	normalizeTS := func(raw *string) *string {
		if raw == nil {
			return nil
		}
		t := strings.TrimSpace(*raw)
		if len(t) == 10 {
			t = t + "T18:00:00Z"
		}
		return &t
	}
	stageDue := normalizeTS(req.StageDueAt)
	if stageDue == nil && req.Status != currentStatus {
		days := map[string]int{"screening": 2, "shortlisted": 3, "interviewing": 5, "selected": 3}[req.Status]
		if days > 0 {
			auto := time.Now().AddDate(0, 0, days).Format(time.RFC3339)
			stageDue = &auto
		}
	}
	interviewAt := normalizeTS(req.InterviewAt)

	bonusExpr := "bonus_status"
	if req.Status == "onboarded" {
		bonusExpr = "CASE WHEN bonus_status = 'paid' THEN 'paid' WHEN COALESCE(source,'referral') = 'referral' AND referral_bonus > 0 THEN 'due' ELSE 'none' END"
	}
	if req.Status == "rejected" {
		bonusExpr = "'none'"
	}
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE job_referrals SET
		  status = $2,
		  hr_note = COALESCE(NULLIF($3,''), hr_note),
		  bonus_status = `+bonusExpr+`,
		  recruiter_id = CASE WHEN $6::boolean THEN $7::uuid ELSE recruiter_id END,
		  stage_due_at = CASE WHEN $8::text IS NULL THEN stage_due_at WHEN $8 = '' THEN NULL ELSE $8::timestamptz END,
		  interview_at = CASE WHEN $9::text IS NULL THEN interview_at WHEN $9 = '' THEN NULL ELSE $9::timestamptz END,
		  joining_date = CASE WHEN $10::text IS NULL THEN joining_date WHEN $10 = '' THEN NULL ELSE $10::date END,
		  target_onboarding_date = CASE WHEN $11::text IS NULL THEN target_onboarding_date WHEN $11 = '' THEN NULL ELSE $11::date END,
		  decided_by = $4,
		  decided_at = now(),
		  updated_at = now()
		WHERE id = $1 AND workspace_id = client_workspace_id($5) AND (status <> 'onboarded' OR $2 = 'onboarded')`,
		id, req.Status, req.HRNote, p.UserID, p.OrgID, recTouched, recUUID, stageDue, interviewAt, req.JoiningDate, req.TargetOnboardingDate)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("candidate not found or already onboarded"))
		return
	}
	// Sync updated target onboarding date to linked provisional user if already registered.
	if req.TargetOnboardingDate != nil && strings.TrimSpace(*req.TargetOnboardingDate) != "" {
		_, _ = h.DB.Exec(r.Context(), `
			UPDATE users SET onboarding_due_at = $2::date, updated_at = now()
			WHERE workspace_id = client_workspace_id($1)
			  AND (source_referral_id = $3::uuid OR id = (SELECT invited_user_id FROM job_referrals WHERE id = $3::uuid))
			  AND onboarding_status IN ('pending','submitted','rejected')`,
			p.OrgID, strings.TrimSpace(*req.TargetOnboardingDate), id)
	}
	var referrer *uuid.UUID
	var reqID uuid.UUID
	var candidate, jobTitle, bonusStatus string
	var bonus float64
	_ = h.DB.QueryRow(r.Context(), `
		SELECT referrer_id, requisition_id, candidate_name, bonus_status,
		       (SELECT title FROM job_requisitions WHERE id = job_referrals.requisition_id), referral_bonus
		FROM job_referrals WHERE id = $1`, id).Scan(&referrer, &reqID, &candidate, &bonusStatus, &jobTitle, &bonus)
	if req.Status == "onboarded" {
		_, _ = h.DB.Exec(r.Context(), `
			UPDATE job_requisitions r SET status = 'filled', updated_at = now()
			WHERE r.id = $1 AND r.status = 'open'
			  AND (SELECT count(*) FROM job_referrals jr WHERE jr.requisition_id = r.id AND jr.status = 'onboarded') >= r.positions`, reqID)
	}
	if referrer != nil && req.Status != currentStatus {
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
			VALUES ($1, $2, 'approval', $3, $4, '/referrals')`, p.OrgID, *referrer, title, body)
	}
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
	var referrer *uuid.UUID
	var candidate string
	var bonus float64
	_ = h.DB.QueryRow(r.Context(), `SELECT referrer_id, candidate_name, referral_bonus FROM job_referrals WHERE id = $1`, id).Scan(&referrer, &candidate, &bonus)
	if referrer != nil {
		_, _ = h.DB.Exec(r.Context(), `
			INSERT INTO notifications(org_id, user_id, kind, title, body, link)
			VALUES ($1, $2, 'approval', 'Referral bonus paid',
			        'Your referral bonus of ' || $3 || ' for ' || $4 || ' has been paid. Thank you for referring!', '/referrals')`,
			p.OrgID, *referrer, fmt.Sprintf("%.0f", bonus), candidate)
	}
	services.JSON(w, http.StatusOK, map[string]any{"bonus_status": "paid"})
}
