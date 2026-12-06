package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestPasswordPolicy(t *testing.T) {
	policy := PasswordPolicy{MinLength: 12, MaxLength: 128, RequireUpper: true, RequireLower: true, RequireNumber: true, RequireSpecial: true}
	tests := []struct {
		name, password string
		valid          bool
	}{
		{"valid", "StrongPass!2026", true},
		{"too short", "Sp!2026abcd", false},
		{"no upper", "strongpass!2026", false},
		{"no lower", "STRONGPASS!2026", false},
		{"no number", "StrongPass!word", false},
		{"no special", "StrongPass2026", false},
		{"unicode length", "Strong🔐Pass2026", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := policy.Validate(tt.password) == nil; got != tt.valid {
				t.Fatalf("Validate() valid=%v, want %v", got, tt.valid)
			}
		})
	}
}

func TestPasswordCredentialCompatibility(t *testing.T) {
	raw := "StrongPass!2026"
	legacy := sha256Hex(raw)
	stored, err := bcrypt.GenerateFromPassword([]byte(legacy), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("GenerateFromPassword() err=%v", err)
	}
	if !passwordMatches(string(stored), raw) {
		t.Fatal("original password was rejected by the existing credential hash")
	}
	if !passwordMatches(string(stored), legacy) {
		t.Fatal("legacy SHA-256 credential payload was rejected")
	}
	if passwordMatches(string(stored), "IncorrectPass!2026") {
		t.Fatal("incorrect password was accepted")
	}
	if got := normalizePassword(raw); got != legacy {
		t.Fatal("original password did not retain the existing storage derivation")
	}
	if got := normalizePassword(legacy); got != legacy {
		t.Fatal("legacy credential payload was derived more than once")
	}
}

func TestTOTPVerificationAndEncryption(t *testing.T) {
	secret := "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	at := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	code, err := totpCode(secret, at)
	if err != nil || len(code) != 6 {
		t.Fatalf("totpCode() code=%q err=%v", code, err)
	}
	if !verifyTOTP(secret, code, at) || !verifyTOTP(secret, code, at.Add(20*time.Second)) {
		t.Fatal("valid current-window TOTP was rejected")
	}
	if verifyTOTP(secret, code, at.Add(2*time.Minute)) || verifyTOTP(secret, "00000x", at) {
		t.Fatal("expired or malformed TOTP was accepted")
	}
	sealed, err := sealSecret(secret, "test-key")
	if err != nil || sealed == secret {
		t.Fatalf("sealSecret() err=%v", err)
	}
	opened, err := openSecret(sealed, "test-key")
	if err != nil || opened != secret {
		t.Fatalf("openSecret()=%q err=%v", opened, err)
	}
	if _, err := openSecret(sealed, "wrong-key"); err == nil {
		t.Fatal("wrong encryption key unexpectedly decrypted secret")
	}
}

func TestCookieAttributesAndCSRF(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "https://api.example.test/api/v1/auth/login", nil)
	w := httptest.NewRecorder()
	cfg := CookieConfig{Secure: true, SameSite: http.SameSiteNoneMode, RefreshTTL: time.Hour}
	csrf, err := setAuthCookies(w, r, cfg, "access", "refresh", 900)
	if err != nil || csrf == "" {
		t.Fatalf("setAuthCookies() err=%v", err)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 3 {
		t.Fatalf("got %d cookies, want 3", len(cookies))
	}
	for _, c := range cookies {
		if !c.Secure || c.SameSite != http.SameSiteNoneMode {
			t.Fatalf("cookie %s lacks production attributes", c.Name)
		}
		if (c.Name == csrfCookieName) == c.HttpOnly {
			t.Fatalf("cookie %s has incorrect HttpOnly=%v", c.Name, c.HttpOnly)
		}
	}
	r.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
	r.Header.Set("X-CSRF-Token", csrf)
	if !ValidCSRF(r) {
		t.Fatal("matching CSRF pair was rejected")
	}
	r.Header.Set("X-CSRF-Token", "wrong")
	if ValidCSRF(r) {
		t.Fatal("mismatched CSRF pair was accepted")
	}
}

func TestLockoutWindow(t *testing.T) {
	p := LockoutPolicy{MaxFailures: 5, Duration: 15 * time.Minute}
	now := time.Now()
	future := now.Add(time.Minute)
	past := now.Add(-time.Minute)
	if !p.locked(&future, now) || p.locked(&past, now) || p.locked(nil, now) {
		t.Fatal("lockout window evaluation is incorrect")
	}
}
