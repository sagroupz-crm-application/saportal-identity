package handler

import (
	"net/http"

	"identity/services"
)

type mfaCodeRequest struct {
	Code string `json:"code"`
}

type mfaVerifyRequest struct {
	ChallengeToken string `json:"challenge_token"`
	Code           string `json:"code"`
}

// MFAStatus tells the signed-in user whether authenticator MFA is active.
func (h *Handler) MFAStatus(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	c, err := h.candidateByID(r, p.UserID.String())
	if err != nil {
		services.Error(w, r, services.Unauthorized("account unavailable"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"enabled": c.mfaEnabled})
}

// MFASetup generates a new encrypted secret. Enabling it requires a valid code.
func (h *Handler) MFASetup(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	c, err := h.candidateByID(r, p.UserID.String())
	if err != nil {
		services.Error(w, r, services.Unauthorized("account unavailable"))
		return
	}
	if c.mfaEnabled {
		services.Error(w, r, services.Conflict("MFA is already enabled"))
		return
	}
	secret, err := generateTOTPSecret()
	if err != nil {
		services.Error(w, r, err)
		return
	}
	sealed, err := sealSecret(secret, h.MFAEncryptionKey)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.DB.Exec(r.Context(), `UPDATE users SET mfa_secret_encrypted=$2, mfa_enabled=false, mfa_confirmed_at=NULL WHERE id=$1`, p.UserID, sealed); err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "user", p.UserID, "mfa_setup", "", `{"enabled":false}`)
	services.JSON(w, http.StatusOK, map[string]string{"secret": secret, "otpauth_url": authenticatorURL(secret, c.email)})
}

// MFAEnable activates the most recently generated secret after verification.
func (h *Handler) MFAEnable(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req mfaCodeRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	c, err := h.candidateByID(r, p.UserID.String())
	if err != nil || c.mfaSecretEncrypted == nil {
		services.Error(w, r, services.BadRequest("start MFA setup first"))
		return
	}
	secret, err := openSecret(*c.mfaSecretEncrypted, h.MFAEncryptionKey)
	if err != nil || !verifyTOTP(secret, req.Code, h.now()) {
		services.Error(w, r, services.BadRequest("invalid or expired authenticator code"))
		return
	}
	if _, err := h.DB.Exec(r.Context(), `UPDATE users SET mfa_enabled=true, mfa_confirmed_at=now() WHERE id=$1`, p.UserID); err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "user", p.UserID, "mfa_enabled", "", `{"enabled":true}`)
	services.JSON(w, http.StatusOK, map[string]bool{"enabled": true})
}

// MFAVerify completes a password-authenticated login challenge.
func (h *Handler) MFAVerify(w http.ResponseWriter, r *http.Request) {
	var req mfaVerifyRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	claims, err := h.JWT.Parse(req.ChallengeToken)
	if err != nil || claims.TokenType != "mfa" {
		services.Error(w, r, services.Unauthorized("invalid or expired MFA challenge"))
		return
	}
	c, err := h.candidateByID(r, claims.Subject)
	if err != nil || !c.mfaEnabled || c.mfaSecretEncrypted == nil {
		services.Error(w, r, services.Unauthorized("MFA is not enabled for this account"))
		return
	}
	if h.Lockout.normalized().locked(c.lockedUntil, h.now()) {
		services.Error(w, r, services.Unauthorized("account temporarily locked"))
		return
	}
	secret, err := openSecret(*c.mfaSecretEncrypted, h.MFAEncryptionKey)
	if err != nil || !verifyTOTP(secret, req.Code, h.now()) {
		h.registerFailure(r, c.id)
		services.Error(w, r, services.Unauthorized("invalid or expired authenticator code"))
		return
	}
	h.resetFailures(r, c.id)
	h.issueTokens(w, r, c, loadMenus(r, h, c.roleID))
}

// MFADisable requires both the existing session and a current MFA code.
func (h *Handler) MFADisable(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req mfaCodeRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	c, err := h.candidateByID(r, p.UserID.String())
	if err != nil || !c.mfaEnabled || c.mfaSecretEncrypted == nil {
		services.Error(w, r, services.BadRequest("MFA is not enabled"))
		return
	}
	secret, err := openSecret(*c.mfaSecretEncrypted, h.MFAEncryptionKey)
	if err != nil || !verifyTOTP(secret, req.Code, h.now()) {
		services.Error(w, r, services.BadRequest("invalid or expired authenticator code"))
		return
	}
	if _, err := h.DB.Exec(r.Context(), `UPDATE users SET mfa_enabled=false, mfa_secret_encrypted=NULL, mfa_confirmed_at=NULL WHERE id=$1`, p.UserID); err != nil {
		services.Error(w, r, err)
		return
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "user", p.UserID, "mfa_disabled", "", `{"enabled":false}`)
	services.JSON(w, http.StatusOK, map[string]bool{"enabled": false})
}
