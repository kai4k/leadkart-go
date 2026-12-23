//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request
// HTTP uses t.Context() (auto-canceled on test end).

// ADR 0071 (owner decision 2026-11-23: "We never delete any data"): the routes that
// anonymised a person or deleted a company are gone, and the lifecycle that remains
// (a person active or inactive, a company active or suspended) still works end to end,
// with every refusal of an inactive account exactly as before.
package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_RemovedErasureRoutes_AreGone(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	v := f.RegisterAndLogin(t, "gone")
	su := f.MintPlatformTokenWith(t, nil, true)
	for _, rt := range []struct{ what, method, path string }{
		{"anonymise a user", http.MethodPost, "/api/v1/users/" + v.MembershipID + "/anonymise"},
		{"anonymise a person", http.MethodPost, "/api/v1/platform/persons/" + v.PersonID + "/anonymise"},
		{"mark a company for deletion", http.MethodPost, "/api/v1/tenants/" + v.TenantID + "/mark-for-deletion"},
		{"restore a company", http.MethodPost, "/api/v1/tenants/" + v.TenantID + "/restore"},
		{"delete a company", http.MethodDelete, "/api/v1/platform/tenants/" + v.TenantID},
	} {
		r := f.AuthedJSON(t, rt.method, rt.path, su, map[string]string{"reason": "must not exist"})
		if r.Status != http.StatusNotFound && r.Status != http.StatusMethodNotAllowed {
			t.Errorf("%s: %s %s = %d %s, want the route to be gone (404 or 405)", rt.what, rt.method, rt.path, r.Status, r.Body)
		}
	}
	// Nothing happened to the person or the company.
	if got := f.TenantStatusOf(t, v.TenantID); got != "active" {
		t.Errorf("tenant status %q after the removed routes were called, want active", got)
	}
	p, err := db.New(f.Pool).GetPersonByID(t.Context(), identitytest.UUID(t, v.PersonID))
	if err != nil || !p.IsActive {
		t.Errorf("person is_active = %v (%v), want true", p.IsActive, err)
	}
}

func TestHTTP_PersonAndCompanyLifecycle_OnlyActiveInactiveAndActiveSuspended(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "lifeonly")
	m := f.CreateMember(t, owner, "lifemember")

	// A person is switched inactive and back; the row is never removed.
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left the team"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}
	if got := f.GetUser(t, owner.AccessToken, m.MembershipID); got.Status != "left" {
		t.Fatalf("membership status %q after deactivate, want left (the row is kept)", got.Status)
	}
	// The refusal is exactly an unknown email's: same status and body.
	wrong := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: m.Password, DeviceLabel: "d"})
	unknown := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: "nobody-" + ids.NewV7().String()[24:] + "@http.test", Password: m.Password, DeviceLabel: "d"})
	if wrong.Status != http.StatusUnauthorized || hosttest.SurfaceOf(wrong) != hosttest.SurfaceOf(unknown) {
		t.Fatalf("login of a deactivated member %+v differs from an unknown email %+v", hosttest.SurfaceOf(wrong), hosttest.SurfaceOf(unknown))
	}
	// Back in, with the fresh temporary password the reactivation issued (re-review 2 RR2-C1).
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/reactivate", owner.AccessToken, nil)
	f.WantStatus(t, "reactivate", r, http.StatusCreated)
	f.WantMustChange(t, "login after reactivate", m.Email, hosttest.DecodeInto[ports.ReactivateUserResponse](t, r.Body).TemporaryPassword)

	// A company is suspended and activated again; its status is never anything else.
	f.SuspendTenantHTTP(t, owner.TenantID)
	if got := f.TenantStatusOf(t, owner.TenantID); got != "suspended" {
		t.Fatalf("tenant status %q after suspend, want suspended", got)
	}
	f.ActivateTenantHTTP(t, owner.TenantID)
	if got := f.TenantStatusOf(t, owner.TenantID); got != "active" {
		t.Fatalf("tenant status %q after activate, want active", got)
	}

	// The database refuses any other company status.
	if err := identitytest.ForceTenantStatus(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), "pending_deletion", false); err == nil {
		t.Error("the database accepted the status pending_deletion; the status check must refuse it")
	}
	if err := identitytest.ForceTenantStatus(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), "deleted", false); err == nil {
		t.Error("the database accepted the status deleted; the status check must refuse it")
	}
}
