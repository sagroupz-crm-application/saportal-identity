package services

import (
	"context"
	"net/http"
	"testing"
)

func TestRequestClientIPAndTrustedProxy(t *testing.T) {
	t.Setenv("TRUSTED_PROXY_IPS", "10.20.0.0/16")
	request, _ := http.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "192.0.2.20:1234"
	request.Header.Set("X-SA-Client-IP", "198.51.100.40")
	if got := RequestClientIP(request); got != "192.0.2.20" {
		t.Fatalf("untrusted peer spoofed client IP: %q", got)
	}
	request.RemoteAddr = "10.20.4.5:8080"
	if got := RequestClientIP(request); got != "198.51.100.40" {
		t.Fatalf("trusted gateway client IP not used: %q", got)
	}
	request.Header.Set("X-SA-Client-IP", "not-an-ip")
	if got := RequestClientIP(request); got != "10.20.4.5" {
		t.Fatalf("invalid forwarded IP must fall back to direct peer: %q", got)
	}
	ctx := WithClientIP(context.Background(), "2001:db8::1")
	if got := ClientIPFromContext(ctx); got != "2001:db8::1" {
		t.Fatalf("context IP not preserved: %q", got)
	}
}
