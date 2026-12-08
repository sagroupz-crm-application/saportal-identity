package handler

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"identity/services"
)

// ssoStateStore holds short-lived OAuth state values in memory. Pending
// logins are discarded on restart, which is acceptable for a 10-minute TTL.
type ssoStateStore struct {
	mu     sync.Mutex
	values map[string]time.Time
}

var ssoStates = &ssoStateStore{values: map[string]time.Time{}}

func (s *ssoStateStore) new() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	v := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, exp := range s.values {
		if now.After(exp) {
			delete(s.values, k)
		}
	}
	s.values[v] = now.Add(10 * time.Minute)
	return v
}

func (s *ssoStateStore) take(v string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.values[v]
	if !ok || time.Now().After(exp) {
		return false
	}
	delete(s.values, v)
	return true
}

type ssoEndpoints struct {
	authorize string
	token     string
	userinfo  string
}

func (h *Handler) ssoConfig(provider string) (clientID, clientSecret string, ep ssoEndpoints, ok bool) {
	switch provider {
	case "google":
		if h.GoogleClientID == "" || h.GoogleSecret == "" {
			return "", "", ep, false
		}
		return h.GoogleClientID, h.GoogleSecret, ssoEndpoints{
			authorize: "https://accounts.google.com/o/oauth2/v2/auth",
			token:     "https://oauth2.googleapis.com/token",
			userinfo:  "https://openidconnect.googleapis.com/v1/userinfo",
		}, true
	case "microsoft":
		if h.MicrosoftClientID == "" || h.MicrosoftSecret == "" {
			return "", "", ep, false
		}
		tenant := h.MicrosoftTenant
		if tenant == "" {
			tenant = "common"
		}
		base := "https://login.microsoftonline.com/" + tenant + "/oauth2/v2.0"
		return h.MicrosoftClientID, h.MicrosoftSecret, ssoEndpoints{
			authorize: base + "/authorize",
			token:     base + "/token",
			userinfo:  "https://graph.microsoft.com/v1.0/me",
		}, true
	}
	return "", "", ep, false
}

func (h *Handler) ssoCallbackURL(provider string) string {
	// The browser hits the web origin; the gateway proxies /api/v1 to identity.
	return h.PublicBaseURL + "/api/v1/auth/sso/" + provider + "/callback"
}

// SSOConfig is a public, unauthenticated descriptor of the sign-in options
// the deployment exposes. The login page renders buttons from this.
func (h *Handler) SSOConfig(w http.ResponseWriter, r *http.Request) {
	_, _, _, googleOK := h.ssoConfig("google")
	_, _, _, microsoftOK := h.ssoConfig("microsoft")
	services.JSON(w, http.StatusOK, map[string]any{
		"google_sso":    googleOK,
		"microsoft_sso": microsoftOK,
		"otp_enabled":   true,
	})
}

// SSOStart redirects the browser to the provider authorization page.
func (h *Handler) SSOStart(w http.ResponseWriter, r *http.Request) {
	provider := r.PathValue("provider")
	clientID, _, ep, ok := h.ssoConfig(provider)
	if !ok {
		http.Redirect(w, r, h.PublicBaseURL+"/?sso_error=not_configured", http.StatusFound)
		return
	}
	q := url.Values{
		"client_id":     {clientID},
		"redirect_uri":  {h.ssoCallbackURL(provider)},
		"response_type": {"code"},
		"scope":         {"openid email profile"},
		"state":         {ssoStates.new()},
	}
	if provider == "microsoft" {
		q.Set("scope", "openid profile email User.Read offline_access")
	}
	http.Redirect(w, r, ep.authorize+"?"+q.Encode(), http.StatusFound)
}

type ssoProfile struct {
	Subject string
	Email   string
	Name    string
}

// SSOCallback completes the OAuth flow: exchanges the code, loads the
// profile, resolves the local user, sets auth cookies and redirects back to
// the web app with the session user in the URL fragment.
func (h *Handler) SSOCallback(w http.ResponseWriter, r *http.Request) {
	provider := r.PathValue("provider")
	fail := func(code string) {
		http.Redirect(w, r, h.PublicBaseURL+"/?sso_error="+code, http.StatusFound)
	}
	clientID, clientSecret, ep, ok := h.ssoConfig(provider)
	if !ok {
		fail("not_configured")
		return
	}
	if r.URL.Query().Get("error") != "" {
		fail("denied")
		return
	}
	if !ssoStates.take(r.URL.Query().Get("state")) {
		fail("state")
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		fail("state")
		return
	}

	tokenForm := url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"redirect_uri": {h.ssoCallbackURL(provider)},
		"client_id":    {clientID},
	}
	if provider == "microsoft" {
		tokenForm.Set("client_secret", clientSecret)
	}
	req, err := http.NewRequest(http.MethodPost, ep.token, strings.NewReader(tokenForm.Encode()))
	if err != nil {
		fail("upstream")
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if provider == "google" {
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(clientSecret))
	}
	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		fail("upstream")
		return
	}
	defer resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&tok) != nil || tok.AccessToken == "" {
		fail("upstream")
		return
	}

	ureq, err := http.NewRequest(http.MethodGet, ep.userinfo, nil)
	if err != nil {
		fail("upstream")
		return
	}
	ureq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	ureq.Header.Set("Accept", "application/json")
	uresp, err := client.Do(ureq)
	if err != nil {
		fail("upstream")
		return
	}
	defer uresp.Body.Close()
	if uresp.StatusCode != http.StatusOK {
		fail("upstream")
		return
	}
	var profile map[string]any
	if json.NewDecoder(uresp.Body).Decode(&profile) != nil {
		fail("upstream")
		return
	}
	p := normalizeProfile(provider, profile)
	if p.Email == "" || p.Subject == "" {
		fail("no_email")
		return
	}

	c, ok := h.resolveSSOUser(r, provider, p)
	if !ok {
		fail("account_not_found")
		return
	}
	h.completeSSO(w, r, c)
}

func normalizeProfile(provider string, m map[string]any) ssoProfile {
	p := ssoProfile{
		Subject: str(m["sub"]),
		Email:   str(m["email"]),
		Name:    str(m["name"]),
	}
	if provider == "microsoft" {
		p.Subject = str(m["id"])
		if p.Email == "" {
			p.Email = str(m["mail"])
		}
		if p.Email == "" {
			p.Email = str(m["userPrincipalName"])
		}
		if p.Name == "" {
			p.Name = str(m["displayName"])
		}
	}
	return p
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// resolveSSOUser links the provider identity to a local user: first by an
// existing sso_identities row, then by matching email.
func (h *Handler) resolveSSOUser(r *http.Request, provider string, p ssoProfile) (authCandidate, bool) {
	var userID string
	err := h.DB.QueryRow(r.Context(),
		`SELECT user_id::text FROM sso_identities WHERE provider=$1 AND provider_subject=$2`,
		provider, p.Subject).Scan(&userID)
	if err != nil {
		// Link by email; only one active account may match.
		rows, qerr := h.DB.Query(r.Context(), `
			SELECT u.id::text FROM users u
			JOIN client_workspaces cw ON cw.id = u.workspace_id AND cw.status='active'
			WHERE u.is_active AND lower(u.email::text) = lower($1)`, p.Email)
		if qerr != nil {
			return authCandidate{}, false
		}
		defer rows.Close()
		for rows.Next() {
			if userID != "" {
				return authCandidate{}, false // ambiguous
			}
			_ = rows.Scan(&userID)
		}
		if userID == "" {
			return authCandidate{}, false
		}
		if _, err := h.DB.Exec(r.Context(),
			`INSERT INTO sso_identities (user_id, provider, provider_subject, email)
			 VALUES ($1,$2,$3,$4) ON CONFLICT (provider, provider_subject) DO NOTHING`,
			userID, provider, p.Subject, p.Email); err != nil {
			return authCandidate{}, false
		}
	}
	row := h.DB.QueryRow(r.Context(), `
		SELECT u.id, u.org_id, u.name, u.first_name, u.last_name, u.username::text,
		       u.email::text, u.password_hash, u.role, u.role_id, ro.name,
		       u.failed_login_attempts, u.locked_until, u.mfa_enabled, u.mfa_secret_encrypted
		FROM users u
		JOIN client_workspaces cw ON cw.id = u.workspace_id AND cw.status = 'active'
		LEFT JOIN roles ro ON ro.id = u.role_id
		WHERE u.id = $1 AND u.is_active`, userID)
	c, err := h.scanCandidate(row)
	if err != nil {
		return authCandidate{}, false
	}
	return c, true
}

// completeSSO issues cookies exactly like a password login and redirects the
// browser to /sso with the session user encoded in the fragment.
func (h *Handler) completeSSO(w http.ResponseWriter, r *http.Request, c authCandidate) {
	access, err := h.JWT.IssueAccess(c.id, c.orgID, c.role, c.email)
	if err != nil {
		http.Redirect(w, r, h.PublicBaseURL+"/?sso_error=upstream", http.StatusFound)
		return
	}
	refresh, err := h.JWT.IssueRefresh(c.id, c.orgID, c.role, c.email)
	if err != nil {
		http.Redirect(w, r, h.PublicBaseURL+"/?sso_error=upstream", http.StatusFound)
		return
	}
	user := UserDTO{ID: c.id, OrgID: c.orgID, Name: c.name, FirstName: c.firstName, LastName: c.lastName,
		Username: c.username, Email: c.email, Role: c.role, RoleID: c.roleID, RoleName: c.roleName,
		Menus: loadMenus(r, h, c.roleID), IsActive: true}
	_ = h.DB.QueryRow(r.Context(), `SELECT must_change_password FROM users WHERE id=$1`, c.id).Scan(&user.MustChangePassword)
	_, _ = h.DB.Exec(r.Context(), `UPDATE users SET last_login_at=now() WHERE id=$1`, c.id)
	var wsID uuid.UUID
	var wsCode, wsName string
	if err := h.DB.QueryRow(r.Context(), `
		SELECT cw.id, cw.code, cw.name FROM client_workspaces cw
		JOIN organizations o ON o.workspace_id = cw.id WHERE o.id = $1`, c.orgID).
		Scan(&wsID, &wsCode, &wsName); err == nil {
		user.WorkspaceID, user.WorkspaceCode, user.WorkspaceName = &wsID, &wsCode, &wsName
	}
	csrf, err := setAuthCookies(w, r, h.Cookies, access, refresh, h.AccessTTLSeconds)
	if err != nil {
		http.Redirect(w, r, h.PublicBaseURL+"/?sso_error=upstream", http.StatusFound)
		return
	}
	fragment, _ := json.Marshal(map[string]any{
		"user": user, "csrf_token": csrf, "expires_in": h.AccessTTLSeconds,
		"provider": r.PathValue("provider"),
	})
	target := fmt.Sprintf("%s/sso#%s", h.PublicBaseURL, base64.RawURLEncoding.EncodeToString(fragment))
	http.Redirect(w, r, target, http.StatusFound)
}
