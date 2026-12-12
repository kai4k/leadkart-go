package signin_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestSignin_FingerprintIgnoresOrderAndSeesAStampChange(t *testing.T) {
	t.Parallel()
	a := refreshtoken.Proof{MembershipID: "m1", Stamp: "s1"}
	b := refreshtoken.Proof{MembershipID: "m2", Stamp: "s2"}
	if signin.Fingerprint([]refreshtoken.Proof{a, b}) != signin.Fingerprint([]refreshtoken.Proof{b, a}) {
		t.Error("the fingerprint depends on the order of the proofs")
	}
	moved := refreshtoken.Proof{MembershipID: "m2", Stamp: "s3"}
	if signin.Fingerprint([]refreshtoken.Proof{a, b}) == signin.Fingerprint([]refreshtoken.Proof{a, moved}) {
		t.Error("a changed stamp left the fingerprint as it was")
	}
}

func TestSignin_OpenKeepsOnlyCompaniesWhoseMembersMaySignIn(t *testing.T) {
	t.Parallel()
	cs := []signin.Company{
		{Slug: "live", TenantStatus: tenant.StatusActive},
		{Slug: "paused", TenantStatus: tenant.StatusSuspended},
	}
	got := signin.Open(cs)
	if len(got) != 1 || got[0].Slug != "live" {
		t.Fatalf("Open = %v, want only the active company", got)
	}
}

func TestSignin_TemporaryPasswordExpiresAtItsDeadline(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	if (signin.Candidate{}).TemporaryPasswordExpired(now) {
		t.Error("a password with no deadline expired")
	}
	c := signin.Candidate{TemporaryPasswordExpiresAt: now}
	if !c.TemporaryPasswordExpired(now) || c.TemporaryPasswordExpired(now.Add(-time.Second)) {
		t.Error("the deadline is the first instant it is expired")
	}
}
