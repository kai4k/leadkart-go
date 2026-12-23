//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// An impersonation session names the company it acts in: the web prints
// "Impersonating <company>" on every page, and after a reload (or when another tab
// opened a different session) it must read that name from the API.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_Impersonation_SessionNamesItsCompany_CurrentNameNeverAnothers(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "namea")
	tenantB := f.RegisterAndLogin(t, "nameb")
	f.RenameTenant(t, tenantA, "Alpha Remedies")
	f.RenameTenant(t, tenantB, "Bravo Labs")

	opTok, sessA := f.OpenImpersonation(t, tenantA.TenantID)
	// A second session by the same operator, against the other tenant.
	respB := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", opTok,
		ports.CreateImpersonationSessionRequest{TargetTenantID: tenantB.TenantID, Reason: "ticket 4712 second session", DurationMinutes: 30})
	if respB.Status != http.StatusCreated {
		t.Fatalf("create second session: %d %s", respB.Status, respB.Body)
	}
	var sessB ports.CreateImpersonationSessionResponse
	if err := json.Unmarshal(respB.Body, &sessB); err != nil {
		t.Fatal(err)
	}

	// create -> the name is present.
	if sessA.TenantDisplayName != "Alpha Remedies" || sessB.TenantDisplayName != "Bravo Labs" {
		t.Errorf("create responses tenant_display_name = %q / %q, want Alpha Remedies / Bravo Labs", sessA.TenantDisplayName, sessB.TenantDisplayName)
	}

	// list -> each session carries its own company's name.
	names := func() map[string]string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/impersonation/sessions", opTok, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("list sessions: %d %s", r.Status, r.Body)
		}
		out := map[string]string{}
		for _, s := range hosttest.JsonObject(t, r)["sessions"].([]any) {
			m := s.(map[string]any)
			n, _ := m["tenant_display_name"].(string)
			out[m["session_id"].(string)] = n
		}
		return out
	}
	if got := names(); got[sessA.SessionID] != "Alpha Remedies" || got[sessB.SessionID] != "Bravo Labs" {
		t.Errorf("list names = %v, want A=Alpha Remedies B=Bravo Labs", got)
	}

	// An impersonation token reads its OWN session's name (and nothing of another's).
	ctx := func(tok string) (id, name string) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", tok, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("capabilities: %d %s", r.Status, r.Body)
		}
		imp, ok := hosttest.JsonObject(t, r)["impersonation"].(map[string]any)
		if !ok {
			t.Fatalf("capabilities under a session carries no impersonation object: %s", r.Body)
		}
		id, _ = imp["session_id"].(string)
		name, _ = imp["tenant_display_name"].(string)
		return id, name
	}
	if id, name := ctx(sessA.AccessToken); id != sessA.SessionID || name != "Alpha Remedies" {
		t.Errorf("session A token reads (%q, %q)", id, name)
	}
	if id, name := ctx(sessB.AccessToken); id != sessB.SessionID || name != "Bravo Labs" {
		t.Errorf("session B token reads (%q, %q)", id, name)
	}
	// Listing sessions is a platform route: the impersonation token cannot read the list.
	f.RequireImpersonationRefused(t, "an impersonation token lists sessions", http.MethodGet, "/api/v1/platform/impersonation/sessions", sessA.AccessToken, nil)

	// A rename shows on the next read, on both surfaces.
	f.RenameTenant(t, tenantA, "Alpha Renamed")
	if got := names(); got[sessA.SessionID] != "Alpha Renamed" || got[sessB.SessionID] != "Bravo Labs" {
		t.Errorf("list names after rename = %v", got)
	}
	if _, name := ctx(sessA.AccessToken); name != "Alpha Renamed" {
		t.Errorf("capabilities name after rename = %q, want Alpha Renamed", name)
	}

	// A normal (non-impersonation) token has no impersonation object.
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", tenantA.AccessToken, nil)
	if _, has := hosttest.JsonObject(t, r)["impersonation"]; has {
		t.Errorf("capabilities of an ordinary token carries an impersonation object: %s", r.Body)
	}
}
