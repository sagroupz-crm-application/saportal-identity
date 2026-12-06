// Package routes — middleware.go: auth, RBAC, logging, CORS, rate limit.
package routes

import (
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"identity/handler"
	"identity/services"
)

// Health returns a liveness handler for this service.
func Health(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok","service":"` + name + `"}`))
	}
}

// Authn validates a bearer or web-session access JWT and stores the Principal.
func Authn(m *services.Manager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := ""
			cookieAuth := false
			h := r.Header.Get("Authorization")
			if strings.HasPrefix(h, "Bearer ") {
				token = strings.TrimPrefix(h, "Bearer ")
			} else if cookie, err := r.Cookie("sap_access"); err == nil {
				token, cookieAuth = cookie.Value, true
			}
			if token == "" {
				services.Error(w, r, services.Unauthorized("missing access credentials"))
				return
			}
			if cookieAuth && !handler.ValidCSRF(r) {
				services.Error(w, r, services.Forbidden("invalid CSRF token"))
				return
			}
			claims, err := m.Parse(token)
			if err != nil {
				services.Error(w, r, services.Unauthorized("invalid or expired token"))
				return
			}
			if claims.TokenType != "access" {
				services.Error(w, r, services.Unauthorized("access token required"))
				return
			}
			p, err := services.PrincipalFrom(claims)
			if err != nil {
				services.Error(w, r, services.Unauthorized("malformed token subject"))
				return
			}
			next.ServeHTTP(w, r.WithContext(services.WithPrincipal(r.Context(), p)))
		})
	}
}

// RequireRole allows only the given roles (super_admin always passes).
func RequireRole(roles ...services.Role) func(http.Handler) http.Handler {
	allowed := map[services.Role]bool{}
	for _, r := range roles {
		allowed[r] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := services.FromContext(r.Context())
			if !ok {
				services.Error(w, r, services.Unauthorized("unauthenticated"))
				return
			}
			if p.Role == services.RoleSuperAdmin || allowed[p.Role] {
				next.ServeHTTP(w, r)
				return
			}
			services.Error(w, r, services.Forbidden("insufficient role"))
		})
	}
}

// RequirePermission enforces a workspace-scoped module.action grant. Super
// Admin retains its explicit bypass; legacy roles use their prior route rules.
func RequirePermission(db *services.Pool, key string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := services.FromContext(r.Context())
			if !ok {
				services.Error(w, r, services.Unauthorized("unauthenticated"))
				return
			}
			allowed, err := db.HasPermission(r.Context(), p, key)
			if err != nil {
				services.Error(w, r, err)
				return
			}
			if !allowed {
				services.Error(w, r, services.Forbidden("missing permission: "+key))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Chain applies middlewares left-to-right.
func Chain(h http.Handler, mws ...func(http.Handler) http.Handler) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// Logger logs one structured line per request.
func Logger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		slog.Info("http", "method", r.Method, "path", r.URL.Path,
			"status", sw.status, "dur", time.Since(start).String())
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// CORS supports credentialed browser sessions only from explicit origins.
func CORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowed := map[string]bool{}
		configured := os.Getenv("CORS_ALLOWED_ORIGINS")
		if configured == "" && os.Getenv("APP_ENV") != "prod" {
			configured = "http://localhost:3000,http://localhost:3002,http://localhost:7100,http://127.0.0.1:3000,http://127.0.0.1:3002,http://127.0.0.1:7100"
		}
		for _, value := range strings.Split(configured, ",") {
			if value = strings.TrimSpace(value); value != "" {
				allowed[value] = true
			}
		}
		if allowed[origin] {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Add("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PATCH,PUT,DELETE,OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization,Content-Type,X-Request-Id,X-SA-Client,X-CSRF-Token")
		if r.Method == http.MethodOptions {
			if origin != "" && !allowed[origin] {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ClientIP captures the validated caller IP before authentication or auditing.
func ClientIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(services.WithClientIP(r.Context(), services.RequestClientIP(r))))
	})
}

// RateLimit is a simple per-IP token bucket (requests per second + burst).
func RateLimit(rps float64, burst int) func(http.Handler) http.Handler {
	type bucket struct {
		tokens float64
		last   time.Time
	}
	var mu sync.Mutex
	buckets := map[string]*bucket{}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := services.RequestClientIP(r)
			if ip == "" {
				ip = r.RemoteAddr
			}
			mu.Lock()
			b, ok := buckets[ip]
			if !ok {
				b = &bucket{tokens: float64(burst), last: time.Now()}
				buckets[ip] = b
			}
			elapsed := time.Since(b.last).Seconds()
			b.last = time.Now()
			b.tokens += elapsed * rps
			if b.tokens > float64(burst) {
				b.tokens = float64(burst)
			}
			okReq := b.tokens >= 1
			if okReq {
				b.tokens--
			}
			mu.Unlock()
			if !okReq {
				w.Header().Set("Retry-After", "1")
				services.Error(w, r, &services.APIError{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "too many requests"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
