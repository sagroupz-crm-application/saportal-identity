// Identity service: auth, tokens, RBAC, organization & user management.
// Standalone microservice — build & host independently.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"

	"identity/config"
	"identity/handler"
	"identity/routes"
	"identity/services"
)

func main() {
	cfg := config.Load("identity")
	ctx := context.Background()

	pool, err := services.Connect(ctx, cfg.DataServiceURL, cfg.InternalToken)
	if err != nil {
		slog.Error("dataservice connect failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	jwtm := services.NewManager(cfg.JWTSecret, cfg.JWTAccessTTL, cfg.JWTRefreshTTL)
	h := &handler.Handler{
		DB:               pool,
		JWT:              jwtm,
		AccessTTLSeconds: int64(cfg.JWTAccessTTL / time.Second),
		Cookies: handler.CookieConfig{
			Secure: cfg.CookieSecure, Domain: cfg.CookieDomain,
			SameSite: cfg.CookieSameSite, RefreshTTL: cfg.JWTRefreshTTL,
		},
		PasswordPolicy: handler.PasswordPolicy{
			MinLength: cfg.PasswordMin, MaxLength: cfg.PasswordMax,
			RequireUpper: cfg.PasswordUpper, RequireLower: cfg.PasswordLower,
			RequireNumber: cfg.PasswordNumber, RequireSpecial: cfg.PasswordSpecial,
		},
		Lockout:          handler.LockoutPolicy{MaxFailures: cfg.LockoutFailures, Duration: cfg.LockoutDuration},
		MFAEncryptionKey: cfg.MFAEncryptionKey,
	}

	go h.RunWorkflowWorker(ctx)
	go h.RunAutomationWorker(ctx)

	srv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           routes.New(h, jwtm),
		ReadHeaderTimeout: 5 * time.Second,
	}
	slog.Info("identity listening", "addr", cfg.Addr())
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("serve failed", "err", err)
		os.Exit(1)
	}
}
