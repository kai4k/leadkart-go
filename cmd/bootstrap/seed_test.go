package main

import (
	"strings"
	"testing"
)

// The first operator's password meets the default policy before anything is
// written, and the refusal names rules, not the password.
func TestCheckSuperAdminPassword(t *testing.T) {
	t.Parallel()
	if err := checkSuperAdminPassword("LeadKart!Dev2026"); err != nil {
		t.Fatalf("the documented dev password must pass: %v", err)
	}
	// Owner ruling 2026-11-21: the default is 8 characters with four classes, so the
	// 8-character "changeme" fails on its classes, not its length; 7 characters fail
	// min_length, and 8 with four classes pass.
	err := checkSuperAdminPassword("changeme")
	if err == nil {
		t.Fatal("a weak password must be refused")
	}
	if strings.Contains(err.Error(), "changeme") || !strings.Contains(err.Error(), "requires_uppercase") {
		t.Fatalf("error %q must list the rules and not the password", err)
	}
	err = checkSuperAdminPassword("Ab1!cde")
	if err == nil || !strings.Contains(err.Error(), "min_length") || strings.Contains(err.Error(), "Ab1!cde") {
		t.Fatalf("7 characters: error %v must list min_length and not the password", err)
	}
	if err := checkSuperAdminPassword("Tq7!mzRw"); err != nil {
		t.Fatalf("8 characters with four classes must pass: %v", err)
	}
	// "Ab1!cdef" is the alphabet run behind decorations inside (review PSR-M2).
	if err := checkSuperAdminPassword("Ab1!cdef"); err == nil || !strings.Contains(err.Error(), "breach") {
		t.Fatalf("Ab1!cdef: %v, want the common-password refusal", err)
	}
	// A password built on the operator's own name or email (context-specific words).
	if err := checkSuperAdminPassword("Platform@2026", "ops@leadkart.in", "Platform", "SuperAdmin"); err == nil || !strings.Contains(err.Error(), "breach") {
		t.Fatalf("Platform@2026 for Platform SuperAdmin: %v, want the refusal", err)
	}
	if err := checkSuperAdminPassword("LeadKart!Dev2026", "superadmin@leadkart.local", "Platform", "SuperAdmin"); err != nil {
		t.Fatalf("the documented dev password with the default names must pass: %v", err)
	}
	// The breached and common password block of every other password set (ADR 0068 D13
	// addendum): a composition-passing common password is refused, without naming it.
	for _, common := range []string{"Welcome@123", "Admin@2026", "P@ssw0rd1!"} {
		err := checkSuperAdminPassword(common)
		if err == nil || strings.Contains(err.Error(), common) || !strings.Contains(err.Error(), "breach") {
			t.Fatalf("%q: error %v, want the breached-password refusal without the password", common, err)
		}
	}
}
