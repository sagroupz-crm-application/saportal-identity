// Package handler — auth.go: login, MFA challenge, token refresh, logout.
package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"identity/services"
)

// Handler bundles identity service dependencies.
type Handler struct {
	DB               *services.Pool
	JWT              *services.Manager
	AccessTTLSeconds int64
	Cookies          CookieConfig
	PasswordPolicy   PasswordPolicy
	Lockout          LockoutPolicy
	MFAEncryptionKey string
	WebhookClient    *http.Client
	Blob             *services.Blob
	SMTP             services.MailConfig
	PublicBaseURL    string
	OTPWebhookURL    string
	GoogleClientID   string
	GoogleSecret     string
	MicrosoftClientID string
	MicrosoftSecret   string
	MicrosoftTenant   string
	Now              func() time.Time
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

type loginRequest struct {
	Email     string `json:"email"`
	Password  string `json:"password"`
	Workspace string `json:"workspace"`
}

type tokenResponse struct {
	AccessToken  string  `json:"access_token,omitempty"`
	RefreshToken string  `json:"refresh_token,omitempty"`
	ExpiresIn    int64   `json:"expires_in"`
	User         UserDTO `json:"user"`
	CSRFToken    string  `json:"csrf_token,omitempty"`
}

type mfaChallengeResponse struct {
	MFARequired    bool   `json:"mfa_required"`
	ChallengeToken string `json:"challenge_token"`
	ExpiresIn      int64  `json:"expires_in"`
}

type authCandidate struct {
	id, orgID                     uuid.UUID
	name, hash, email             string
	firstName, lastName, username *string
	role                          services.Role
	roleID                        *uuid.UUID
	roleName                      *string
	failedAttempts                int
	lockedUntil                   *time.Time
	mfaEnabled                    bool
	mfaSecretEncrypted            *string
}

func (h *Handler) scanCandidate(row services.Row) (authCandidate, error) {
	var c authCandidate
	err := row.Scan(&c.id, &c.orgID, &c.name, &c.firstName, &c.lastName, &c.username,
		&c.email, &c.hash, &c.role, &c.roleID, &c.roleName, &c.failedAttempts,
		&c.lockedUntil, &c.mfaEnabled, &c.mfaSecretEncrypted)
	return c, err
}

func (h *Handler) candidates(r *http.Request, email, workspace string) ([]authCandidate, error) {
	rows, err := h.DB.Query(r.Context(), `
		SELECT u.id, u.org_id, u.name, u.first_name, u.last_name, u.username::text,
		       u.email::text, u.password_hash, u.role, u.role_id, ro.name,
		       u.failed_login_attempts, u.locked_until, u.mfa_enabled, u.mfa_secret_encrypted
		FROM users u
		JOIN client_workspaces cw ON cw.id = u.workspace_id AND cw.status = 'active'
		LEFT JOIN roles ro ON ro.id = u.role_id
		WHERE u.is_active AND (lower(u.email::text) = lower($1) OR lower(u.username::text) = lower($1))
		  AND ($2 = '' OR lower(cw.code) = lower($2))`, email, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []authCandidate{}
	for rows.Next() {
		c, err := h.scanCandidate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (h *Handler) registerFailure(r *http.Request, id uuid.UUID) {
	policy := h.Lockout.normalized()
	_, _ = h.DB.Exec(r.Context(), `
		UPDATE users SET
		  failed_login_attempts = failed_login_attempts + 1,
		  locked_until = CASE
		    WHEN failed_login_attempts + 1 >= $2 THEN now() + ($3::text || ' seconds')::interval
		    ELSE locked_until END
		WHERE id = $1`, id, policy.MaxFailures, int(policy.Duration.Seconds()))
}

func (h *Handler) resetFailures(r *http.Request, id uuid.UUID) {
	_, _ = h.DB.Exec(r.Context(), `UPDATE users SET failed_login_attempts=0, locked_until=NULL WHERE id=$1`, id)
}

// Login authenticates within a workspace, applies persistent lockout, and
// returns a limited challenge instead of session tokens when MFA is enabled.
func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	candidates, err := h.candidates(r, strings.TrimSpace(req.Email), strings.TrimSpace(req.Workspace))
	if err != nil {
		services.Error(w, r, err)
		return
	}
	matches := []authCandidate{}
	for _, c := range candidates {
		if h.Lockout.normalized().locked(c.lockedUntil, h.now()) {
			continue
		}
		if passwordMatches(c.hash, req.Password) {
			matches = append(matches, c)
		} else {
			h.registerFailure(r, c.id)
		}
	}
	if len(matches) == 0 {
		services.Error(w, r, services.Unauthorized("invalid credentials or account temporarily locked"))
		return
	}
	if len(matches) > 1 && req.Workspace == "" {
		services.Error(w, r, services.BadRequest("workspace code is required for this email or username"))
		return
	}
	c := matches[0]
	h.resetFailures(r, c.id)
	if c.mfaEnabled {
		if c.mfaSecretEncrypted == nil {
			services.Error(w, r, services.Unauthorized("MFA configuration is unavailable; contact your administrator"))
			return
		}
		challenge, err := h.JWT.IssueMFA(c.id, c.orgID, c.role, c.email)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		services.JSON(w, http.StatusAccepted, mfaChallengeResponse{MFARequired: true, ChallengeToken: challenge, ExpiresIn: 300})
		return
	}
	h.issueTokens(w, r, c, loadMenus(r, h, c.roleID))
}

// sha256Hex returns the lowercase digest used by the existing web credential
// derivation. HTTPS remains mandatory; a derived value is still a credential.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func normalizePassword(s string) string {
	if len(s) == sha256.Size*2 {
		if _, err := hex.DecodeString(s); err == nil {
			return strings.ToLower(s)
		}
	}
	return sha256Hex(s)
}

func passwordMatches(storedHash, provided string) bool {
	if bcrypt.CompareHashAndPassword([]byte(storedHash), []byte(provided)) == nil {
		return true
	}
	return bcrypt.CompareHashAndPassword([]byte(storedHash), []byte(sha256Hex(provided))) == nil
}

func (h *Handler) issueTokens(w http.ResponseWriter, r *http.Request, c authCandidate, menus []string) {
	access, err := h.JWT.IssueAccess(c.id, c.orgID, c.role, c.email)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	refresh, err := h.JWT.IssueRefresh(c.id, c.orgID, c.role, c.email)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	user := UserDTO{ID: c.id, OrgID: c.orgID, Name: c.name, FirstName: c.firstName, LastName: c.lastName,
		Username: c.username, Email: c.email, Role: c.role, RoleID: c.roleID, RoleName: c.roleName,
		Menus: menus, IsActive: true}
	_ = h.DB.QueryRow(r.Context(), `SELECT must_change_password FROM users WHERE id=$1`, c.id).Scan(&user.MustChangePassword)
	// Token rotation is not a new login. Only password/MFA completion records it.
	if r.URL.Path != "/api/v1/auth/refresh" {
		_, _ = h.DB.Exec(r.Context(), `UPDATE users SET last_login_at=now() WHERE id=$1`, c.id)
	}
	var wsID uuid.UUID
	var wsCode, wsName string
	if err := h.DB.QueryRow(r.Context(), `
		SELECT cw.id, cw.code, cw.name FROM client_workspaces cw
		JOIN organizations o ON o.workspace_id = cw.id WHERE o.id = $1`, c.orgID).
		Scan(&wsID, &wsCode, &wsName); err == nil {
		user.WorkspaceID, user.WorkspaceCode, user.WorkspaceName = &wsID, &wsCode, &wsName
	}
	response := tokenResponse{ExpiresIn: h.AccessTTLSeconds, User: user}
	if webClient(r) {
		response.CSRFToken, err = setAuthCookies(w, r, h.Cookies, access, refresh, h.AccessTTLSeconds)
		if err != nil {
			services.Error(w, r, err)
			return
		}
	} else {
		response.AccessToken, response.RefreshToken = access, refresh
	}
	services.JSON(w, http.StatusOK, response)
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// Refresh rotates the refresh token. Cookie clients send an empty JSON object;
// native clients retain the existing refresh_token request field.
func (h *Handler) Refresh(w http.ResponseWriter, r *http.Request) {
	var req refreshRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if webClient(r) && !ValidCSRF(r) {
		services.Error(w, r, services.Forbidden("invalid CSRF token"))
		return
	}
	if req.RefreshToken == "" && webClient(r) {
		if cookie, err := r.Cookie(refreshCookieName); err == nil {
			req.RefreshToken = cookie.Value
		}
	}
	claims, err := h.JWT.Parse(req.RefreshToken)
	if err != nil || claims.TokenType != "refresh" {
		services.Error(w, r, services.Unauthorized("invalid refresh token"))
		return
	}
	c, err := h.candidateByID(r, claims.Subject)
	if err != nil {
		services.Error(w, r, services.Unauthorized("account unavailable"))
		return
	}
	if c.orgID != claims.OrgID {
		services.Error(w, r, services.Unauthorized("workspace membership changed"))
		return
	}
	h.issueTokens(w, r, c, loadMenus(r, h, c.roleID))
}

func (h *Handler) candidateByID(r *http.Request, id string) (authCandidate, error) {
	row := h.DB.QueryRow(r.Context(), `
		SELECT u.id, u.org_id, u.name, u.first_name, u.last_name, u.username::text,
		       u.email::text, u.password_hash, u.role, u.role_id, ro.name,
		       u.failed_login_attempts, u.locked_until, u.mfa_enabled, u.mfa_secret_encrypted
		FROM users u
		JOIN client_workspaces cw ON cw.id=u.workspace_id AND cw.status='active'
		LEFT JOIN roles ro ON ro.id = u.role_id
		WHERE u.id=$1 AND u.is_active`, id)
	return h.scanCandidate(row)
}

// Logout clears browser cookies. Native stateless tokens remain client-managed.
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	if webClient(r) {
		clearAuthCookies(w, r, h.Cookies)
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}
