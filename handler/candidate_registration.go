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

// referralInvite loads and validates an invite token; returns nil (after writing
// the error) when the token is missing, unknown, used, or expired.
func (h *Handler) referralInvite(w http.ResponseWriter, r *http.Request) *struct {
	ReferralID     uuid.UUID
	WorkspaceID    uuid.UUID
	OrgID          uuid.UUID
	ReferrerID     uuid.UUID
	OfferGeneratedBy *uuid.UUID
	CandidateName  string
	CandidateEmail string
	JobTitle       string
	JoiningDate    string
	Company        string
} {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		services.Error(w, r, services.BadRequest("token is required"))
		return nil
	}
	var inv struct {
		ReferralID     uuid.UUID
		WorkspaceID    uuid.UUID
		OrgID          uuid.UUID
		ReferrerID     uuid.UUID
		OfferGeneratedBy *uuid.UUID
		CandidateName  string
		CandidateEmail string
		JobTitle       string
		JoiningDate    string
		Company        string
	}
	err := h.DB.QueryRow(r.Context(), `
		SELECT fr.id, fr.workspace_id, fr.org_id, fr.referrer_id, fr.offer_generated_by,
		       fr.candidate_name, fr.candidate_email,
		       r.title, COALESCE(fr.offer_details->>'joining_date',''), COALESCE(o.name,'')
		FROM job_referrals fr
		JOIN job_requisitions r ON r.id = fr.requisition_id
		LEFT JOIN organizations o ON o.id = fr.workspace_id
		WHERE fr.invite_token = $1
		  AND fr.invite_used_at IS NULL
		  AND fr.invite_expires_at > now()
		  AND fr.status IN ('selected','onboarded')`, token).Scan(
		&inv.ReferralID, &inv.WorkspaceID, &inv.OrgID, &inv.ReferrerID, &inv.OfferGeneratedBy,
		&inv.CandidateName, &inv.CandidateEmail,
		&inv.JobTitle, &inv.JoiningDate, &inv.Company)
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
		"candidate_name":  inv.CandidateName,
		"candidate_email": inv.CandidateEmail,
		"job_title":       inv.JobTitle,
		"joining_date":    inv.JoiningDate,
		"company":         inv.Company,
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

	// Existing provisional account (HR-created) → just set the password.
	var userID uuid.UUID
	err = h.DB.QueryRow(r.Context(), `
		UPDATE users SET password_hash = $2, must_change_password = false, failed_attempts = 0, updated_at = now()
		WHERE workspace_id = $1 AND lower(email) = lower($3) AND onboarding_status IN ('pending','submitted','rejected')
		RETURNING id`, inv.WorkspaceID, string(hash), inv.CandidateEmail).Scan(&userID)

	if err != nil {
		// No provisional account yet → create one (provisional employee).
		name := strings.TrimSpace(inv.CandidateName)
		if name == "" {
			name = inv.CandidateEmail
		}
		first := name
		if parts := strings.Fields(name); len(parts) > 0 {
			first = parts[0]
		}
		var employeeCode *string
		if err := h.DB.QueryRow(r.Context(), `SELECT allocate_number_series($1,'employee_code','{}'::jsonb)`, inv.OrgID).Scan(&employeeCode); err != nil {
			employeeCode = nil
		}
		err = h.DB.QueryRow(r.Context(), `
			INSERT INTO users (workspace_id, org_id, name, first_name, username, email, employee_code, password_hash, role, must_change_password, onboarding_status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'employee', false, 'pending')
			RETURNING id`,
			inv.WorkspaceID, inv.OrgID, name, first, inv.CandidateEmail, inv.CandidateEmail, employeeCode, string(hash)).Scan(&userID)
		if err != nil {
			services.Error(w, r, services.Conflict("an account with this email already exists — try signing in instead"))
			return
		}
		h.DB.Audit(r.Context(), inv.OrgID, userID, "user", userID, "create",
			"","{\"source\":\"candidate_registration\"}")
	}

	if _, err := h.DB.Exec(r.Context(), `
		UPDATE job_referrals SET invite_used_at = now(), updated_at = now() WHERE id = $1`, inv.ReferralID); err != nil {
		services.Error(w, r, err)
		return
	}

	// Notify the referrer and HR (offer generator, else all HR-role users).
	_, _ = h.DB.Exec(r.Context(), `
		INSERT INTO notifications(org_id, user_id, kind, title, body, link)
		VALUES ($1, $2, 'approval', $3, $4, '/referrals')`,
		inv.OrgID, inv.ReferrerID,
		"Your referral activated their account",
		fmt.Sprintf("%s accepted the offer for %s and has started onboarding registration.", inv.CandidateName, inv.JobTitle))
	if inv.OfferGeneratedBy != nil {
		_, _ = h.DB.Exec(r.Context(), `
			INSERT INTO notifications(org_id, user_id, kind, title, body, link)
			VALUES ($1, $2, 'approval', $3, $4, '/referrals')`,
			inv.OrgID, *inv.OfferGeneratedBy,
			"Candidate registered: "+inv.CandidateName,
			fmt.Sprintf("%s set their password and can now complete the onboarding checklist for %s.", inv.CandidateName, inv.JobTitle))
	} else {
		rows, err := h.DB.Query(r.Context(), `
			SELECT u.id FROM users u JOIN roles ro ON ro.id = u.role_id
			WHERE u.workspace_id = $1 AND u.is_active AND ro.base_role = 'hr_admin'`, inv.WorkspaceID)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var hrID uuid.UUID
				if rows.Scan(&hrID) == nil {
					_, _ = h.DB.Exec(r.Context(), `
						INSERT INTO notifications(org_id, user_id, kind, title, body, link)
						VALUES ($1, $2, 'approval', $3, $4, '/referrals')`,
						inv.OrgID, hrID,
						"Candidate registered: "+inv.CandidateName,
						fmt.Sprintf("%s set their password and can now complete the onboarding checklist for %s.", inv.CandidateName, inv.JobTitle))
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
