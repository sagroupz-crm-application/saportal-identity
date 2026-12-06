package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRateLimitPersistsCallerBuckets(t *testing.T) {
	handler := RateLimit(0.0001, 2)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	request := func(remote string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if got := request("192.0.2.10:1000").Code; got != http.StatusNoContent {
			t.Fatalf("request %d within burst returned %d", attempt, got)
		}
	}
	limited := request("192.0.2.10:1001")
	if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") == "" {
		t.Fatalf("third immediate request was not limited correctly: %d, headers=%v", limited.Code, limited.Header())
	}
	if got := request("192.0.2.11:1000").Code; got != http.StatusNoContent {
		t.Fatalf("different caller inherited another caller's limit: %d", got)
	}
	ipv6 := request("[2001:db8::1]:1000")
	if ipv6.Code != http.StatusNoContent {
		t.Fatalf("IPv6 caller was not handled: %d", ipv6.Code)
	}
}
