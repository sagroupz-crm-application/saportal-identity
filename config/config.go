// Package config loads service configuration from environment variables.
package config

import (
	"bufio"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// loadDotEnv populates environment variables from a .env file in the working
// directory when present. Real environment variables always win.
func loadDotEnv() {
	f, err := os.Open(".env")
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k == "" {
			continue
		}
		if _, exists := os.LookupEnv(k); !exists {
			_ = os.Setenv(k, v)
		}
	}
}

// Config is the configuration for this service.
type Config struct {
	Env              string
	ServiceName      string
	HTTPPort         int
	DataServiceURL   string
	InternalToken    string
	RedisURL         string
	JWTSecret        string
	JWTAccessTTL     time.Duration
	JWTRefreshTTL    time.Duration
	CookieSecure     bool
	CookieDomain     string
	CookieSameSite   http.SameSite
	PasswordMin      int
	PasswordMax      int
	PasswordUpper    bool
	PasswordLower    bool
	PasswordNumber   bool
	PasswordSpecial  bool
	LockoutFailures  int
	LockoutDuration  time.Duration
	MFAEncryptionKey string
	BlobEndpoint     string
	BlobBucket       string
	BlobRegion       string
	BlobAccessKey    string
	BlobSecretKey    string
	SMTPHost         string
	SMTPPort         int
	SMTPUser         string
	SMTPPass         string
	SMTPFrom         string
	GoogleMapsAPIKey string
	PublicBaseURL    string // public web origin used in emailed links (registration etc.)
	// OTP delivery: OTP_WEBHOOK_URL receives a JSON POST {to, message, kind}
	// for WhatsApp/SMS providers; empty disables the channel (email still works).
	OTPWebhookURL    string
	GoogleClientID   string
	GoogleSecret     string
	MicrosoftClientID string
	MicrosoftSecret   string
	MicrosoftTenant   string
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getint(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func getbool(key string, def bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

func getdur(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

func sameSite(v string) http.SameSite {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "strict":
		return http.SameSiteStrictMode
	case "none":
		return http.SameSiteNoneMode
	default:
		return http.SameSiteLaxMode
	}
}

// Load reads configuration for the given service name.
func Load(serviceName string) Config {
	loadDotEnv()
	env := getenv("APP_ENV", "dev")
	jwtSecret := getenv("JWT_SECRET", "dev-secret-change-me")
	secure := getbool("COOKIE_SECURE", env == "prod")
	site := sameSite(getenv("COOKIE_SAME_SITE", "Lax"))
	if site == http.SameSiteNoneMode {
		secure = true // browsers and the security baseline require this pair
	}
	return Config{
		Env: env, ServiceName: serviceName,
		HTTPPort:       getint("HTTP_PORT", 8080),
		DataServiceURL: getenv("DATASERVICE_URL", "http://localhost:8000"),
		InternalToken:  getenv("INTERNAL_TOKEN", "dev-internal-token"),
		RedisURL:       getenv("REDIS_URL", "redis://localhost:6379/0"),
		JWTSecret:      jwtSecret,
		JWTAccessTTL:   getdur("JWT_ACCESS_TTL", 15*time.Minute),
		JWTRefreshTTL:  getdur("JWT_REFRESH_TTL", 7*24*time.Hour),
		CookieSecure:   secure, CookieDomain: getenv("COOKIE_DOMAIN", ""), CookieSameSite: site,
		PasswordMin: getint("PASSWORD_MIN_LENGTH", 12), PasswordMax: getint("PASSWORD_MAX_LENGTH", 128),
		PasswordUpper: getbool("PASSWORD_REQUIRE_UPPER", true), PasswordLower: getbool("PASSWORD_REQUIRE_LOWER", true),
		PasswordNumber: getbool("PASSWORD_REQUIRE_NUMBER", true), PasswordSpecial: getbool("PASSWORD_REQUIRE_SPECIAL", true),
		LockoutFailures: getint("AUTH_LOCKOUT_FAILURES", 5), LockoutDuration: getdur("AUTH_LOCKOUT_DURATION", 15*time.Minute),
		MFAEncryptionKey: getenv("MFA_ENCRYPTION_KEY", jwtSecret),
		BlobEndpoint:     getenv("BLOB_ENDPOINT", "http://localhost:9000"), BlobBucket: getenv("BLOB_BUCKET", "saportal-docs"),
		BlobRegion: getenv("BLOB_REGION", "us-east-1"), BlobAccessKey: getenv("BLOB_ACCESS_KEY", "minioadmin"),
		BlobSecretKey: getenv("BLOB_SECRET_KEY", "minioadmin"), SMTPHost: getenv("SMTP_HOST", "localhost"),
		SMTPPort: getint("SMTP_PORT", 1025), SMTPUser: getenv("SMTP_USER", ""), SMTPPass: getenv("SMTP_PASS", ""),
		SMTPFrom: getenv("SMTP_FROM", "no-reply@saportal.local"), GoogleMapsAPIKey: getenv("GOOGLE_MAPS_API_KEY", ""),
		PublicBaseURL: strings.TrimRight(getenv("PUBLIC_BASE_URL", "http://localhost:7100"), "/"),
		OTPWebhookURL: getenv("OTP_WEBHOOK_URL", ""),
		GoogleClientID: getenv("GOOGLE_CLIENT_ID", ""), GoogleSecret: getenv("GOOGLE_CLIENT_SECRET", ""),
		MicrosoftClientID: getenv("MICROSOFT_CLIENT_ID", ""), MicrosoftSecret: getenv("MICROSOFT_CLIENT_SECRET", ""),
		MicrosoftTenant: getenv("MICROSOFT_TENANT", "common"),
	}
}

// Addr returns the listen address for the HTTP server.
func (c Config) Addr() string { return fmt.Sprintf(":%d", c.HTTPPort) }
