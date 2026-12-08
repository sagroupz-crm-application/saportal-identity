package handler

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"time"

	"golang.org/x/crypto/bcrypt"

	"identity/services"
)

const (
	otpLength     = 6
	otpTTL        = 10 * time.Minute
	otpMaxAttempts = 5
)

type forgotPasswordRequest struct {
	Email string `json:"email"`
}

type resetPasswordRequest struct {
	Email       string `json:"email"`
	OTP         string `json:"otp"`
	NewPassword string `json:"new_password"`
}

func generateOTP() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func hashOTP(otp string) string {
	sum := sha256.Sum256([]byte(otp))
	return hex.EncodeToString(sum[:])
}

// deliverOTPWebhook posts the OTP to the configured WhatsApp/SMS provider.
// Best-effort: failures never block the request.
func (h *Handler) deliverOTPWebhook(to, message string) {
	if h.OTPWebhookURL == "" || to == "" {
		return
	}
	payload, _ := json.Marshal(map[string]string{
		"to": to, "message": message, "kind": "password_reset_otp",
	})
	client := h.WebhookClient
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	req, err := http.NewRequest(http.MethodPost, h.OTPWebhookURL, bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err == nil && resp != nil {
		resp.Body.Close()
	}
}

// ForgotPassword issues a 6-digit OTP and delivers it over email and the
// WhatsApp/SMS webhook. The response is always generic so the endpoint cannot
// be used to enumerate accounts.
func (h *Handler) ForgotPassword(w http.ResponseWriter, r *http.Request) {
	var req forgotPasswordRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	email := trim(req.Email)
	if email == "" {
		services.Error(w, r, services.BadRequest("email is required"))
		return
	}
	candidates, err := h.candidates(r, email, "")
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if len(candidates) == 0 {
		services.JSON(w, http.StatusOK, map[string]string{"message": "if the account exists, a reset code has been sent"})
		return
	}
	c := candidates[0]

	otp, err := generateOTP()
	if err != nil {
		services.Error(w, r, err)
		return
	}
	// Invalidate any previous unconsumed codes for this user.
	if _, err := h.DB.Exec(r.Context(),
		`UPDATE password_reset_otps SET consumed_at=now() WHERE user_id=$1 AND consumed_at IS NULL`, c.id); err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.DB.Exec(r.Context(),
		`INSERT INTO password_reset_otps (user_id, otp_hash, expires_at) VALUES ($1,$2,now()+interval '10 minutes')`,
		c.id, hashOTP(otp)); err != nil {
		services.Error(w, r, err)
		return
	}

	var mobile *string
	_ = h.DB.QueryRow(r.Context(), `SELECT NULLIF(COALESCE(mobile, phone), '') FROM users WHERE id=$1`, c.id).Scan(&mobile)

	if h.SMTP.Enabled() {
		body := fmt.Sprintf("Dear %s,\n\nYour SA Portal password reset code is: %s\n\nIt expires in 10 minutes. If you did not request this, ignore this message.\n\n— SA Portal", c.name, otp)
		_ = h.SMTP.Send(c.email, "SA Portal password reset code", body)
	}
	if mobile != nil {
		h.deliverOTPWebhook(*mobile, fmt.Sprintf("SA Portal password reset code: %s (valid 10 minutes)", otp))
	}

	services.JSON(w, http.StatusOK, map[string]string{"message": "if the account exists, a reset code has been sent"})
}

// ResetPassword verifies an OTP and sets the new password.
func (h *Handler) ResetPassword(w http.ResponseWriter, r *http.Request) {
	var req resetPasswordRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	email, otp := trim(req.Email), trim(req.OTP)
	if email == "" || otp == "" || req.NewPassword == "" {
		services.Error(w, r, services.BadRequest("email, otp and new_password are required"))
		return
	}
	if err := h.PasswordPolicy.Validate(req.NewPassword); err != nil {
		services.Error(w, r, services.BadRequest(err.Error()))
		return
	}
	candidates, err := h.candidates(r, email, "")
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if len(candidates) == 0 {
		services.Error(w, r, services.Unauthorized("invalid or expired code"))
		return
	}
	c := candidates[0]

	var (
		otpID     string
		stored    string
		expiresAt time.Time
		attempts  int
	)
	err = h.DB.QueryRow(r.Context(), `
		SELECT id::text, otp_hash, expires_at, attempts FROM password_reset_otps
		WHERE user_id=$1 AND consumed_at IS NULL
		ORDER BY created_at DESC LIMIT 1`, c.id).Scan(&otpID, &stored, &expiresAt, &attempts)
	if err != nil || h.now().After(expiresAt) || attempts >= otpMaxAttempts {
		services.Error(w, r, services.Unauthorized("invalid or expired code"))
		return
	}

	// Constant-time comparison against the stored digest.
	if subtleCompareHex(stored, hashOTP(otp)) != 0 {
		_, _ = h.DB.Exec(r.Context(), `UPDATE password_reset_otps SET attempts=attempts+1 WHERE id=$1`, otpID)
		services.Error(w, r, services.Unauthorized("invalid or expired code"))
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(normalizePassword(req.NewPassword)), bcrypt.DefaultCost)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if _, err := h.DB.Exec(r.Context(), `UPDATE users SET password_hash=$2, must_change_password=false,
		failed_login_attempts=0, locked_until=NULL, updated_at=now() WHERE id=$1`, c.id, string(hash)); err != nil {
		services.Error(w, r, err)
		return
	}
	_, _ = h.DB.Exec(r.Context(), `UPDATE password_reset_otps SET consumed_at=now() WHERE id=$1`, otpID)
	h.DB.Audit(r.Context(), c.orgID, c.id, "user", c.id, "password_reset_otp", "", `{"channel":"otp"}`)
	services.JSON(w, http.StatusOK, map[string]bool{"reset": true})
}

// subtleCompareHex compares two lowercase hex digests without early exit.
func subtleCompareHex(a, b string) int {
	ab, _ := hex.DecodeString(a)
	bb, _ := hex.DecodeString(b)
	if len(ab) != len(bb) {
		return 1
	}
	var v byte
	for i := range ab {
		v |= ab[i] ^ bb[i]
	}
	return int(v)
}

func trim(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		s = s[:len(s)-1]
	}
	return s
}
