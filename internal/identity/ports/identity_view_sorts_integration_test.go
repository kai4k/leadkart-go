//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
)

// W3 lists plan 5, E6: every view of an identity list answers each sort the list declares, or
// refuses it as not offered.
func TestHTTP_Identity_ViewSorts(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "identityviews")
	views := map[string]map[string]string{ // route -> view -> the query that opens it
		"GET /api/v1/users": {"": "/api/v1/users?"},
		"GET /api/v1/permission-requests": {
			"requester": "/api/v1/permission-requests?role=requester",
			"approver":  "/api/v1/permission-requests?role=approver",
		},
		"GET /api/v1/tenants/{tenantId}/audit/events": {
			"": "/api/v1/tenants/" + owner.TenantID + "/audit/events?",
		},
	}
	for _, spec := range identityports.ListSpecs() {
		for view, path := range views[spec.Route] {
			offered, narrowed := spec.ViewSorts[view]
			for _, s := range spec.Sorts {
				sort := s.Sort.String()
				r := f.AuthedJSON(t, http.MethodGet, path+"&sort="+sort, owner.AccessToken, nil)
				switch {
				case !narrowed || slices.Contains(offered, sort):
					if r.Status != http.StatusOK {
						t.Errorf("%s view %q sort %s: %d %s, want 200", spec.Key, view, sort, r.Status, r.Body)
					}
				case r.Status != http.StatusBadRequest || !hosttest.JsonHasError(r.Body, "sort_not_offered"):
					t.Errorf("%s view %q sort %s: %d %s, want 400 sort_not_offered", spec.Key, view, sort, r.Status, r.Body)
				}
			}
		}
		if len(views[spec.Route]) == 0 {
			t.Errorf("%s: no view listed for %s", spec.Key, spec.Route)
		}
	}
	// the view's narrowing, held here so a missing ViewSorts entry cannot pass the loop above
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests?role=requester&sort=created:asc", owner.AccessToken, nil)
	if r.Status != http.StatusBadRequest || !hosttest.JsonHasError(r.Body, "sort_not_offered") {
		t.Errorf("requester history oldest first: %d %s, want 400 sort_not_offered", r.Status, r.Body)
	}
}
