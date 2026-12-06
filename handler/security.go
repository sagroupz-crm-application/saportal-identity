package handler

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	accessCookieName  = "sap_access"
	refreshCookieName = "sap_refresh"
	csrfCookieName    = "sap_csrf"
)

// CookieConfig controls browser-session cookies. Production uses Secure by
// default; SameSite=None is rejected unless Secure is also enabled.
type CookieConfig struct {
	Secure     bool
	Domain     string
	SameSite   http.SameSite
	RefreshTTL time.Duration
}

func webClient(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-SA-Client")), "web")
}

func randomToken(size int) (string, error) {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (c CookieConfig) cookie(r *http.Request, name, value string, maxAge int) *http.Cookie {
	sameSite := c.SameSite
	if sameSite == 0 {
		sameSite = http.SameSiteLaxMode
	}
	return &http.Cookie{
		Name: name, Value: value, Path: "/", Domain: c.Domain,
		HttpOnly: name != csrfCookieName, Secure: c.Secure,
		SameSite: sameSite, MaxAge: maxAge,
	}
}

func setAuthCookies(w http.ResponseWriter, r *http.Request, cfg CookieConfig, access, refresh string, accessTTL int64) (string, error) {
	csrf, err := randomToken(32)
	if err != nil {
		return "", err
	}
	http.SetCookie(w, cfg.cookie(r, accessCookieName, access, int(accessTTL)))
	http.SetCookie(w, cfg.cookie(r, refreshCookieName, refresh, int(cfg.RefreshTTL.Seconds())))
	http.SetCookie(w, cfg.cookie(r, csrfCookieName, csrf, int(cfg.RefreshTTL.Seconds())))
	return csrf, nil
}

func clearAuthCookies(w http.ResponseWriter, r *http.Request, cfg CookieConfig) {
	for _, name := range []string{accessCookieName, refreshCookieName, csrfCookieName} {
		c := cfg.cookie(r, name, "", -1)
		c.Expires = time.Unix(1, 0)
		http.SetCookie(w, c)
	}
}

// ValidCSRF implements the double-submit cookie check for cookie-authenticated
// mutations. Bearer-only native clients do not use this check.
func ValidCSRF(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return true
	}
	cookie, err := r.Cookie(csrfCookieName)
	if err != nil || len(cookie.Value) < 32 {
		return false
	}
	header := r.Header.Get("X-CSRF-Token")
	return len(header) == len(cookie.Value) && subtle.ConstantTimeCompare([]byte(header), []byte(cookie.Value)) == 1
}

// PasswordPolicy is applied to original passwords before client-side password
// derivation. It is deliberately independent from the stored bcrypt hash.
type PasswordPolicy struct {
	MinLength      int
	MaxLength      int
	RequireUpper   bool
	RequireLower   bool
	RequireNumber  bool
	RequireSpecial bool
}

func (p PasswordPolicy) normalized() PasswordPolicy {
	if p.MinLength < 8 {
		p.MinLength = 12
	}
	if p.MaxLength < p.MinLength || p.MaxLength > 1024 {
		p.MaxLength = 128
	}
	return p
}

func (p PasswordPolicy) Validate(password string) error {
	p = p.normalized()
	runes := []rune(password)
	if len(runes) < p.MinLength {
		return fmt.Errorf("password must contain at least %d characters", p.MinLength)
	}
	if len(runes) > p.MaxLength {
		return fmt.Errorf("password must contain no more than %d characters", p.MaxLength)
	}
	var upper, lower, number, special bool
	for _, r := range runes {
		switch {
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsLower(r):
			lower = true
		case unicode.IsDigit(r):
			number = true
		case unicode.IsPunct(r) || unicode.IsSymbol(r):
			special = true
		}
	}
	missing := []string{}
	if p.RequireUpper && !upper {
		missing = append(missing, "an uppercase letter")
	}
	if p.RequireLower && !lower {
		missing = append(missing, "a lowercase letter")
	}
	if p.RequireNumber && !number {
		missing = append(missing, "a number")
	}
	if p.RequireSpecial && !special {
		missing = append(missing, "a special character")
	}
	if len(missing) > 0 {
		return fmt.Errorf("password must contain %s", strings.Join(missing, ", "))
	}
	return nil
}

// LockoutPolicy controls successive password failures. A successful login
// resets the counter; elapsed locks automatically permit a new attempt.
type LockoutPolicy struct {
	MaxFailures int
	Duration    time.Duration
}

func (p LockoutPolicy) normalized() LockoutPolicy {
	if p.MaxFailures < 3 {
		p.MaxFailures = 5
	}
	if p.Duration < time.Minute {
		p.Duration = 15 * time.Minute
	}
	return p
}

func (p LockoutPolicy) locked(lockedUntil *time.Time, now time.Time) bool {
	return lockedUntil != nil && lockedUntil.After(now)
}

// TOTP helpers implement RFC 4226/6238 using authenticator-app defaults.
func generateTOTPSecret() (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b), nil
}

func totpCode(secret string, at time.Time) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil || len(key) < 10 {
		return "", errors.New("invalid authenticator secret")
	}
	counter := uint64(at.UTC().Unix() / 30)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := (uint32(sum[offset])&0x7f)<<24 | uint32(sum[offset+1])<<16 | uint32(sum[offset+2])<<8 | uint32(sum[offset+3])
	return fmt.Sprintf("%06d", value%1_000_000), nil
}

func verifyTOTP(secret, code string, at time.Time) bool {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != 6 {
		return false
	}
	for _, r := range code {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	for _, offset := range []time.Duration{-30 * time.Second, 0, 30 * time.Second} {
		expected, err := totpCode(secret, at.Add(offset))
		if err == nil && subtle.ConstantTimeCompare([]byte(expected), []byte(code)) == 1 {
			return true
		}
	}
	return false
}

func authenticatorURL(secret, email string) string {
	label := url.PathEscape("SA Portal:" + email)
	return "otpauth://totp/" + label + "?secret=" + url.QueryEscape(secret) + "&issuer=SA%20Portal&algorithm=SHA1&digits=6&period=30"
}

// sealSecret encrypts MFA secrets with a deployment-specific AES-GCM key.
func sealSecret(plain, keyMaterial string) (string, error) {
	key := sha256.Sum256([]byte(keyMaterial))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return base64.RawStdEncoding.EncodeToString(sealed), nil
}

func openSecret(sealed, keyMaterial string) (string, error) {
	payload, err := base64.RawStdEncoding.DecodeString(sealed)
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(keyMaterial))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(payload) < gcm.NonceSize() {
		return "", errors.New("invalid encrypted secret")
	}
	plain, err := gcm.Open(nil, payload[:gcm.NonceSize()], payload[gcm.NonceSize():], nil)
	return string(plain), err
}
