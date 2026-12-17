package auth

import (
	"strings"
	"testing"
)

func TestValidatePasswordRejectsOver72Bytes(t *testing.T) {
	if err := ValidatePassword("ValidPass123"); err != nil {
		t.Fatalf("valid password rejected: %v", err)
	}
	longASCII := strings.Repeat("a", 73)
	if err := ValidatePassword(longASCII); err == nil {
		t.Fatal("expected 73-byte ASCII password to be rejected")
	}
	// 25 3-byte UTF-8 chars = 75 bytes (> 72 byte bcrypt cap).
	longUTF8 := strings.Repeat("汉", 25)
	if err := ValidatePassword(longUTF8); err == nil {
		t.Fatal("expected 75-byte UTF-8 password to be rejected")
	}
}

func TestValidateEmailRejectsDisplayNameAndAngles(t *testing.T) {
	if err := ValidateEmail("creator@example.com"); err != nil {
		t.Fatalf("valid email rejected: %v", err)
	}
	for _, bad := range []string{"Alice <creator@example.com>", "<creator@example.com>", "creator@example.com (Alice)"} {
		if err := ValidateEmail(bad); err == nil {
			t.Fatalf("expected %q to be rejected by ValidateEmail", bad)
		}
	}
}
