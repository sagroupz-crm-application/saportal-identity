package handler

import "testing"

func TestRandomPasswordIsUniqueAndMeetsBaselinePolicy(t *testing.T) {
	policy := PasswordPolicy{MinLength: 12, MaxLength: 128, RequireUpper: true, RequireLower: true, RequireNumber: true, RequireSpecial: true}
	seen := map[string]bool{}
	for range 20 {
		password := randomPassword()
		if seen[password] {
			t.Fatal("cryptographically generated temporary password repeated")
		}
		seen[password] = true
		if err := policy.Validate(password); err != nil {
			t.Fatalf("generated password does not meet baseline policy: %v", err)
		}
	}
}
