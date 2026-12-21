// Package handler — candidate_registration.go: secure one-click registration for
// referred candidates. HR generates an offer letter → a single-use invite token
// is issued → the candidate opens /register?token=… (public), sets a password,
// and gets a provisional employee account that flows into self-onboarding.
package handler

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"identity/services"
)

const inviteValidity = 14 * 24 * time.Hour

type candidateInvite struct {
	ReferralID           uuid.UUID
	WorkspaceID          uuid.UUID
	OrgID                uuid.UUID
	DivisionID           *uuid.UUID
	HiringManagerID      uuid.UUID
	ReferrerID           *uuid.UUID
	RecruiterID          *uuid.UUID
	OfferGeneratedBy     *uuid.UUID
	TargetRoleID         *uuid.UUID
	TargetBaseRole       string
	CandidateName        string
	CandidateEmail       string
	CandidatePhone       string
	JobTitle             string
	JoiningDate          string
	TargetOnboardingDate string
	Company              string
}

// referralInvite loads and validates an invite token; returns nil (after writing
// the error) when the token is missing, unknown, used, or expired.
func (h *Handler) referralInvite(w http.ResponseWriter, r *http.Request) *candidateInvite {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		services.Error(w, r, services.BadRequest("token is required"))
		return nil
	}
	var inv candidateInvite
	err := h.DB.QueryRow(r.Context(), `
		SELECT fr.id, fr.workspace_id, fr.org_id, r.division_id, r.created_by,
		       fr.referrer_id, COALESCE(fr.recruiter_id, r.recruiter_id, fr.offer_generated_by), fr.offer_generated_by,
		       r.target_role_id, COALESCE(ro.base_role::text, 'employee'),
		       fr.candidate_name, fr.candidate_email, COALESCE(fr.candidate_phone,''),
		       r.title,
		       COALESCE(fr.joining_date::text, fr.offer_details->>'joining_date',''),
		       COALESCE(fr.target_onboarding_date::text, fr.joining_date::text, fr.offer_details->>'joining_date', r.target_hire_date::text, ''),
		       COALESCE(o.name,'')
		FROM job_referrals fr
		JOIN job_requisitions r ON r.id = fr.requisition_id
		LEFT JOIN roles ro ON ro.id = r.target_role_id
		LEFT JOIN organizations o ON o.id = fr.workspace_id
		WHERE fr.invite_token = $1
		  AND fr.invite_used_at IS NULL
		  AND fr.invite_expires_at > now()
		  AND fr.status IN ('selected','onboarded')`, token).Scan(
		&inv.ReferralID, &inv.WorkspaceID, &inv.OrgID, &inv.DivisionID, &inv.HiringManagerID,
		&inv.ReferrerID, &inv.RecruiterID, &inv.OfferGeneratedBy,
		&inv.TargetRoleID, &inv.TargetBaseRole,
		&inv.CandidateName, &inv.CandidateEmail, &inv.CandidatePhone,
		&inv.JobTitle, &inv.JoiningDate, &inv.TargetOnboardingDate, &inv.Company)
	if err != nil {
		slog.Warn("referral invite lookup failed", "err", err)
		services.Error(w, r, services.BadRequest("this registration link is invalid, already used, or expired — contact HR for a new one"))
		return nil
	}
	return &inv
}

// GetCandidateRegistration is the public pre-fill endpoint for the registration page.
func (h *Handler) GetCandidateRegistration(w http.ResponseWriter, r *http.Request) {
	inv := h.referralInvite(w, r)
	if inv == nil {
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{
		"candidate_name":         inv.CandidateName,
		"candidate_email":        inv.CandidateEmail,
		"job_title":              inv.JobTitle,
		"joining_date":           inv.JoiningDate,
		"target_onboarding_date": inv.TargetOnboardingDate,
		"company":                inv.Company,
	})
}

// CompleteCandidateRegistration sets the candidate's password. If no account
// exists yet for the email, a provisional employee account is created (the same
// shape HR creates with onboarding=true) and flows into self-onboarding.
func (h *Handler) CompleteCandidateRegistration(w http.ResponseWriter, r *http.Request) {
	inv := h.referralInvite(w, r)
	if inv == nil {
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if err := h.PasswordPolicy.Validate(req.Password); err != nil {
		services.Error(w, r, services.BadRequest(err.Error()))
		return
	}
	stored := normalizePassword(req.Password)
	hash, err := bcrypt.GenerateFromPassword([]byte(stored), bcrypt.DefaultCost)
	if err != nil {
		services.Error(w, r, err)
		return
	}

	targetOrgID := inv.OrgID
	if inv.DivisionID != nil && *inv.DivisionID != uuid.Nil {
		targetOrgID = *inv.DivisionID
	}
	dueDate := strings.TrimSpace(inv.TargetOnboardingDate)
	if dueDate == "" {
		dueDate = strings.TrimSpace(inv.JoiningDate)
	}
	if dueDate == "" {
		dueDate = time.Now().AddDate(0, 0, 7).Format("2006-01-02")
	}

	// Existing provisional account (HR-created) → set password and enrich recruitment metadata.
	var userID uuid.UUID
	err = h.DB.QueryRow(r.Context(), `
		UPDATE users SET
		  password_hash = $2,
		  must_change_password = false,
		  failed_attempts = 0,
		  org_id = COALESCE($4, org_id),
		  manager_id = COALESCE(manager_id, $5),
		  date_of_joining = COALESCE(date_of_joining, NULLIF($6,'')::date),
		  onboarding_role = COALESCE(onboarding_role, NULLIF($7,'')),
		  onboarding_role_id = COALESCE(onboarding_role_id, $8),
		  onboarding_due_at = COALESCE(onboarding_due_at, NULLIF($9,'')::date),
		  onboarding_assigned_hr_id = COALESCE(onboarding_assigned_hr_id, $10),
		  source_referral_id = $11,
		  updated_at = now()
		WHERE workspace_id = $1 AND lower(email) = lower($3) AND onboarding_status IN ('pending','submitted','rejected')
		RETURNING id`, inv.WorkspaceID, string(hash), inv.CandidateEmail,
		targetOrgID, inv.HiringManagerID, inv.JoiningDate, inv.TargetBaseRole, inv.TargetRoleID,
		dueDate, inv.RecruiterID, inv.ReferralID).Scan(&userID)

	if err != nil {
		// No provisional account yet → create one (provisional employee) with full recruitment & timeline linkage.
		name := strings.TrimSpace(inv.CandidateName)
		if name == "" {
			name = inv.CandidateEmail
		}
		first := name
		if parts := strings.Fields(name); len(parts) > 0 {
			first = parts[0]
		}
		var employeeCode *string
		if err := h.DB.QueryRow(r.Context(), `SELECT allocate_number_series($1,'employee_code','{}'::jsonb)`, targetOrgID).Scan(&employeeCode); err != nil {
			employeeCode = nil
		}
		err = h.DB.QueryRow(r.Context(), `
			INSERT INTO users (
				workspace_id, org_id, name, first_name, username, email, phone, employee_code,
				password_hash, role, manager_id, date_of_joining, must_change_password,
				onboarding_status, onboarding_role, onboarding_role_id, onboarding_due_at,
				onboarding_assigned_hr_id, source_referral_id
			)
			VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7,''), $8, $9, 'employee', $10, NULLIF($11,'')::date, false,
			        'pending', NULLIF($12,''), $13, NULLIF($14,'')::date, $15, $16)
			RETURNING id`,
			inv.WorkspaceID, targetOrgID, name, first, inv.CandidateEmail, inv.CandidateEmail, inv.CandidatePhone, employeeCode,
			string(hash), inv.HiringManagerID, inv.JoiningDate, inv.TargetBaseRole, inv.TargetRoleID,
			dueDate, inv.RecruiterID, inv.ReferralID).Scan(&userID)
		if err != nil {
			services.Error(w, r, services.Conflict("an account with this email already exists — try signing in instead"))
			return
		}
		h.DB.Audit(r.Context(), targetOrgID, userID, "user", userID, "create",
			"", "{\"source\":\"candidate_registration\"}")
	}

	if _, err := h.DB.Exec(r.Context(), `
		UPDATE job_referrals SET invite_used_at = now(), invited_user_id = $2, updated_at = now() WHERE id = $1`, inv.ReferralID, userID); err != nil {
		services.Error(w, r, err)
		return
	}

	// Notify the referrer (if any) and assigned HR Recruiter / HR team.
	if inv.ReferrerID != nil {
		_, _ = h.DB.Exec(r.Context(), `
			INSERT INTO notifications(org_id, user_id, kind, title, body, link)
			VALUES ($1, $2, 'approval', $3, $4, '/referrals')`,
			inv.OrgID, *inv.ReferrerID,
			"Your referral activated their account",
			fmt.Sprintf("%s accepted the offer for %s and has started onboarding registration.", inv.CandidateName, inv.JobTitle))
	}
	notifyHR := inv.RecruiterID
	if notifyHR == nil {
		notifyHR = inv.OfferGeneratedBy
	}
	if notifyHR != nil {
		_, _ = h.DB.Exec(r.Context(), `
			INSERT INTO notifications(org_id, user_id, kind, title, body, link)
			VALUES ($1, $2, 'approval', $3, $4, '/onboarding?review=1')`,
			inv.OrgID, *notifyHR,
			"Candidate registered: "+inv.CandidateName,
			fmt.Sprintf("%s set their password and entered the onboarding timeline for %s (Due: %s).", inv.CandidateName, inv.JobTitle, dueDate))
	} else {
		rows, err := h.DB.Query(r.Context(), `
			SELECT u.id FROM users u LEFT JOIN roles ro ON ro.id = u.role_id
			WHERE u.workspace_id = $1 AND u.is_active AND (u.role::text = 'hr_admin' OR ro.base_role = 'hr_admin')`, inv.WorkspaceID)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var hrID uuid.UUID
				if rows.Scan(&hrID) == nil {
					_, _ = h.DB.Exec(r.Context(), `
						INSERT INTO notifications(org_id, user_id, kind, title, body, link)
						VALUES ($1, $2, 'approval', $3, $4, '/onboarding?review=1')`,
						inv.OrgID, hrID,
						"Candidate registered: "+inv.CandidateName,
						fmt.Sprintf("%s set their password and entered the onboarding timeline for %s (Due: %s).", inv.CandidateName, inv.JobTitle, dueDate))
				}
			}
		}
	}

	services.JSON(w, http.StatusOK, map[string]any{"email": inv.CandidateEmail, "created": true})
}

// ReferralInviteLink lazily creates (or rotates after expiry/use) the invite
// token for a referral and returns the public registration URL. HR only.
func (h *Handler) ReferralInviteLink(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var token *uuid.UUID
	var expires time.Time
	var used *time.Time
	err := h.DB.QueryRow(r.Context(), `
		SELECT invite_token, COALESCE(invite_expires_at, now()), invite_used_at
		FROM job_referrals
		WHERE id = $1 AND workspace_id = client_workspace_id($2)`, id, p.OrgID).Scan(&token, &expires, &used)
	if err != nil {
		services.Error(w, r, services.NotFound("referral not found"))
		return
	}
	if token == nil || used != nil || time.Now().After(expires) {
		fresh := uuid.New()
		if _, err := h.DB.Exec(r.Context(), `
			UPDATE job_referrals SET invite_token = $2, invite_expires_at = now() + $3::interval,
			       invite_used_at = NULL, updated_at = now()
			WHERE id = $1 AND workspace_id = client_workspace_id($4)`, id, fresh, fmt.Sprintf("%d seconds", int64(inviteValidity.Seconds())), p.OrgID); err != nil {
			services.Error(w, r, err)
			return
		}
		token = &fresh
	}
	services.JSON(w, http.StatusOK, map[string]any{
		"registration_url": h.PublicBaseURL + "/register?token=" + token.String(),
		"expires_at":       time.Now().Add(inviteValidity).UTC().Format(time.RFC3339),
	})
}
