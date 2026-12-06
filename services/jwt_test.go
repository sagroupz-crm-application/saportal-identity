package services

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTokenPurposesAndClaims(t *testing.T) {
	m := NewManager("unit-test-secret", 15*time.Minute, 7*24*time.Hour)
	uid, org := uuid.New(), uuid.New()
	for _, purpose := range []string{"access", "refresh", "mfa"} {
		var token string
		var err error
		switch purpose {
		case "access":
			token, err = m.IssueAccess(uid, org, RoleEmployee, "user@example.test")
		case "refresh":
			token, err = m.IssueRefresh(uid, org, RoleEmployee, "user@example.test")
		case "mfa":
			token, err = m.IssueMFA(uid, org, RoleEmployee, "user@example.test")
		}
		if err != nil {
			t.Fatalf("Issue %s: %v", purpose, err)
		}
		claims, err := m.Parse(token)
		if err != nil || claims.TokenType != purpose || claims.Subject != uid.String() || claims.OrgID != org {
			t.Fatalf("Parse %s returned incorrect claims: %#v, %v", purpose, claims, err)
		}
		if purpose == "mfa" && time.Until(claims.ExpiresAt.Time) > 5*time.Minute {
			t.Fatal("MFA challenge exceeds five-minute lifetime")
		}
	}
}

func TestParseRejectsInvalidToken(t *testing.T) {
	m := NewManager("unit-test-secret", time.Minute, time.Hour)
	if _, err := m.Parse("not-a-jwt"); err == nil {
		t.Fatal("malformed JWT was accepted")
	}
}
