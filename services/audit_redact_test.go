package services

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactAuditJSONRecursively(t *testing.T) {
	raw := `{"password":"plain","nested":{"access_token":"abc","api_key":"xyz","safe":42},"items":[{"clientSecret":"hidden"}],"must_change_password":true,"password_policy":{"min_length":12}}`
	redacted := RedactAuditJSON(raw)
	for _, secret := range []string{"plain", "abc", "xyz", "hidden"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("secret %q survived audit redaction: %s", secret, redacted)
		}
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(redacted), &value); err != nil {
		t.Fatal(err)
	}
	if value["must_change_password"] != true || value["password"] != "[REDACTED]" {
		t.Fatalf("unexpected redaction result: %s", redacted)
	}
	if RedactAuditJSON("not-json") != "" || RedactAuditJSON("") != "" {
		t.Fatal("invalid or empty JSON must not be persisted as audit content")
	}
}
