package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"identity/services"
)

type automationRoundTripFunc func(*http.Request) (*http.Response, error)

func (f automationRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type automationSettingsRow struct{ settings string }

func (r automationSettingsRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("unexpected scan destination count")
	}
	target, ok := dest[0].(*json.RawMessage)
	if !ok {
		return fmt.Errorf("unexpected scan destination %T", dest[0])
	}
	*target = json.RawMessage(r.settings)
	return nil
}

type automationSettingsQuerier struct{ settings string }

func (q automationSettingsQuerier) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec")
}
func (q automationSettingsQuerier) Query(context.Context, string, ...any) (services.Rows, error) {
	return nil, fmt.Errorf("unexpected Query")
}
func (q automationSettingsQuerier) QueryRow(context.Context, string, ...any) services.Row {
	return automationSettingsRow{settings: q.settings}
}

func TestAutomationWebhookDeliveryIsSignedAndAllowlisted(t *testing.T) {
	t.Setenv("SA_TEST_WEBHOOK_SECRET", "unit-test-signing-secret")
	run := automationRun{ID: uuid.New(), EventID: uuid.New(), EventName: "claim.submitted", Subject: "expense_claim", RecordID: uuid.New(), Payload: map[string]any{"total_amount": 25.0}}
	called := 0
	client := &http.Client{Transport: automationRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		called++
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatal(err)
		}
		if request.Method != http.MethodPost || request.URL.String() != "https://hooks.example.com/sa?source=test" {
			t.Errorf("unexpected webhook request: %s %s", request.Method, request.URL)
		}
		if got, want := request.Header.Get("X-SA-Signature"), automationSignature("unit-test-signing-secret", body); got != want {
			t.Errorf("invalid signature: got %q, want %q", got, want)
		}
		if request.Header.Get("X-SA-Event") != run.EventName || request.Header.Get("X-SA-Delivery") != run.ID.String() {
			t.Error("event or delivery header missing")
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil || payload["event"] != run.EventName {
			t.Errorf("invalid webhook payload: %s", body)
		}
		if payload["event_id"] != run.EventID.String() || payload["event_id"] == run.ID.String() {
			t.Errorf("webhook event_id must identify the native event, not the delivery: %s", body)
		}
		return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	h := &Handler{WebhookClient: client}
	q := automationSettingsQuerier{settings: `{"webhook_allowlist":["HOOKS.EXAMPLE.COM"]}`}
	raw := json.RawMessage(`{"url":"https://hooks.example.com/sa?source=test","secret_env":"SA_TEST_WEBHOOK_SECRET"}`)
	if err := h.executeAutomationWebhook(context.Background(), q, run, raw); err != nil {
		t.Fatalf("signed allowlisted webhook failed: %v", err)
	}
	if called != 1 {
		t.Fatalf("webhook transport called %d times", called)
	}

	denied := automationSettingsQuerier{settings: `{"webhook_allowlist":["different.example.com"]}`}
	if err := h.executeAutomationWebhook(context.Background(), denied, run, raw); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("non-allowlisted webhook was not rejected: %v", err)
	}
	if called != 1 {
		t.Fatal("non-allowlisted webhook reached the transport")
	}
}

func TestAutomationWebhookFailureDoesNotLeakSecret(t *testing.T) {
	t.Setenv("SA_TEST_WEBHOOK_SECRET", "do-not-leak-this-value")
	h := &Handler{WebhookClient: &http.Client{Transport: automationRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("dial failed")
	})}}
	q := automationSettingsQuerier{settings: `{"webhook_allowlist":["hooks.example.com"]}`}
	run := automationRun{ID: uuid.New(), EventName: "claim.submitted", Subject: "expense_claim", RecordID: uuid.New(), Payload: map[string]any{}}
	err := h.executeAutomationWebhook(context.Background(), q, run, json.RawMessage(`{"url":"https://hooks.example.com/sa","secret_env":"SA_TEST_WEBHOOK_SECRET"}`))
	if err == nil || strings.Contains(err.Error(), "do-not-leak-this-value") {
		t.Fatalf("webhook error leaked a secret or was missing: %v", err)
	}
}
