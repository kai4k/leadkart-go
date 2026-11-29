//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Integration todo 4: one page_size rule on every keyset list. A page_size that is not a positive
// integer is 400 invalid_page_size (pagination.ParsePageSize), never silently the default.

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

func TestE2E_EveryList_RefusesAPageSizeThatIsNotAPositiveInteger(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "pagesize")
	auditor := mintOperatorJWTExact(t, f.Issuer, f.persons, "0190a000-0000-7000-8000-0000000000e1",
		[]string{permission.IdentityPermissions.Platform.AuditView}, false)
	someID := uuid.NewString()
	lists := []struct{ path, token string }{
		{"/api/v1/users", owner.AccessToken},
		{"/api/v1/users/" + owner.MembershipID + "/reporting-history", owner.AccessToken},
		{"/api/v1/permission-requests?role=requester", owner.AccessToken},
		{"/api/v1/auth/me/activity", owner.AccessToken},
		{"/api/v1/tenants/" + owner.TenantID + "/audit/events", owner.AccessToken},
		{"/api/v1/platform/audit/access", auditor},
		{"/api/v1/inventory/products", owner.AccessToken},
		{"/api/v1/inventory/products/" + someID + "/batches", owner.AccessToken},
		{"/api/v1/inventory/products/" + someID + "/movements", owner.AccessToken},
		{"/api/v1/inventory/batches/" + someID + "/movements", owner.AccessToken},
		{"/api/v1/company/commerce-settings/history", owner.AccessToken},
		{"/api/v1/notifications", owner.AccessToken},
		{"/api/v1/platform/marketplace/leads", owner.AccessToken},
	}
	for _, l := range lists {
		for _, bad := range []string{"abc", "0", "-5", "2.5"} {
			sep := "?"
			for _, c := range l.path {
				if c == '?' {
					sep = "&"
				}
			}
			r := f.authedJSON(t, http.MethodGet, l.path+sep+"page_size="+bad, l.token, nil)
			if r.status != http.StatusBadRequest || errorCode(t, r.body) != "invalid_page_size" {
				t.Errorf("GET %s page_size=%s: %d %s, want 400 invalid_page_size", l.path, bad, r.status, r.body)
			}
		}
		if r := f.authedJSON(t, http.MethodGet, l.path, l.token, nil); r.status == http.StatusBadRequest {
			t.Errorf("GET %s with no page_size: %d %s, want the default page", l.path, r.status, r.body)
		}
	}
}
