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
		SMTP: services.MailConfig{
			Host: cfg.SMTPHost, Port: cfg.SMTPPort, User: cfg.SMTPUser,
			Pass: cfg.SMTPPass, From: cfg.SMTPFrom,
		},
		PublicBaseURL: cfg.PublicBaseURL,
		OTPWebhookURL: cfg.OTPWebhookURL,
		GoogleClientID: cfg.GoogleClientID, GoogleSecret: cfg.GoogleSecret,
		MicrosoftClientID: cfg.MicrosoftClientID, MicrosoftSecret: cfg.MicrosoftSecret,
		MicrosoftTenant: cfg.MicrosoftTenant,
	}
	if cfg.BlobBucket != "" {
		b, err := services.NewBlob(ctx, services.BlobConfig{
			Endpoint: cfg.BlobEndpoint, Bucket: cfg.BlobBucket, Region: cfg.BlobRegion,
			AccessKey: cfg.BlobAccessKey, SecretKey: cfg.BlobSecretKey,
		})
		if err != nil {
			slog.Error("blob client failed", "err", err)
			os.Exit(1)
		}
		h.Blob = b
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
