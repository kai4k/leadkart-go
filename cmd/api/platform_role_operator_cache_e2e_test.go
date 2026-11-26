//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

package main

import "testing"

// The platform operator token a fixture uses for role writes is that fixture's own: signed
// by its issuer and backed by a person row in its database. It used to be cached globally
// under the fixture's URL, and a later test whose httptest server was given the same
// 127.0.0.1:port (ports are reused once a server closes) inherited a token from a closed
// fixture, so TestE2E_RoleWrites_AreLeadKartPlatformAuthority sometimes failed its set-up with
// 401 invalid token (and only inside a full run).
func TestE2E_RoleOperatorToken_IsPerFixtureNotPerURL(t *testing.T) {
	first := newE2EFixture(t)
	second := newE2EFixture(t)
	firstTok := first.roleOperator(t)

	// the second fixture, as if its server had been given the first one's address
	realURL := second.URL
	second.URL = first.URL
	secondTok := second.roleOperator(t)
	second.URL = realURL
	if secondTok == firstTok {
		t.Fatal("a fixture at a reused URL got the role operator token of another fixture")
	}

	// and the second fixture's own token works against its own server
	owner := second.registerAndLogin(t, "operatorcache")
	if id := second.customRole(t, owner.AccessToken, "Probe Role", 60); id == "" {
		t.Fatal("role write as the platform operator returned no id")
	}
}
