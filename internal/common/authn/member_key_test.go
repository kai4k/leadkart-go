package authn_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// Final review N-7(b): the global rate limiter keys a signed-in request by the member behind a
// VERIFIED token. A token that does not verify, no token, or a token with no membership (an
// operator minted without one) names nobody, so the request is keyed by client address.
func TestMemberKey(t *testing.T) {
	t.Parallel()
	const m = "0190a000-0000-7000-8000-0000000000aa"
	cases := []struct {
		name   string
		header string
		v      *fakeVerifier
		want   string
	}{
		{"a verified member", "Bearer tok", &fakeVerifier{claims: &tokenclaims.Claims{TenantID: tenantA, MembershipID: m}}, m},
		{"no token", "", &fakeVerifier{claims: &tokenclaims.Claims{TenantID: tenantA, MembershipID: m}}, ""},
		{"a token that does not verify", "Bearer bad", &fakeVerifier{err: errors.New("bad")}, ""},
		{"a token with no membership", "Bearer tok", &fakeVerifier{claims: &tokenclaims.Claims{TenantID: tenantA}}, ""},
		{"not a bearer scheme", "Basic dXNlcjpwdw==", &fakeVerifier{claims: &tokenclaims.Claims{TenantID: tenantA, MembershipID: m}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRequest(t, tc.header)
			if got := authn.MemberKey(tc.v)(r); got != tc.want {
				t.Fatalf("MemberKey = %q, want %q", got, tc.want)
			}
		})
	}
}
