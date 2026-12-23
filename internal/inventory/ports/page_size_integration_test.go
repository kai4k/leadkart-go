//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Integration todo 4: one page_size rule on every keyset list. A page_size that is not a positive
// integer is 400 invalid_page_size (pagination.ParsePageSize), never silently the default.

package ports_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

func TestHTTP_EveryList_RefusesAPageSizeThatIsNotAPositiveInteger(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "pagesize")
	auditor := hosttest.MintOperatorJWTExact(t, f, "0190a000-0000-7000-8000-0000000000e1",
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
		{"/api/v1/marketplace/leads", owner.AccessToken},
	}
	for _, l := range lists {
		for _, bad := range []string{"abc", "0", "-5", "2.5"} {
			sep := "?"
			for _, c := range l.path {
				if c == '?' {
					sep = "&"
				}
			}
			r := f.AuthedJSON(t, http.MethodGet, l.path+sep+"page_size="+bad, l.token, nil)
			if r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != "invalid_page_size" {
				t.Errorf("GET %s page_size=%s: %d %s, want 400 invalid_page_size", l.path, bad, r.Status, r.Body)
			}
		}
		if r := f.AuthedJSON(t, http.MethodGet, l.path, l.token, nil); r.Status == http.StatusBadRequest {
			t.Errorf("GET %s with no page_size: %d %s, want the default page", l.path, r.Status, r.Body)
		}
	}
}
