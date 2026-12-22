//go:build integration

// arch-test:no-timeout-needed — newPRE2E → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context().

package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// The requester's history pages with its own cursor to the end.
func TestE2E_PermissionRequests_RequesterHistoryPages(t *testing.T) {
	t.Parallel()
	w := newPRE2E(t)
	_, token := w.exec(t)
	perms := permission.IdentityPermissions
	for _, perm := range []string{perms.Tasks.WorkItems.Reassign, perms.Crm.Leads.ReadAll} {
		if r, _ := w.f.requestElevation(t, token, perm); r.status != http.StatusCreated {
			t.Fatalf("submit %s: %d %s", perm, r.status, r.body)
		}
	}
	seen, cursor := map[string]bool{}, ""
	for range 3 {
		r := w.f.authedJSON(t, http.MethodGet, "/api/v1/permission-requests?role=requester&page_size=1&cursor="+url.QueryEscape(cursor), token, nil)
		if r.status != http.StatusOK {
			t.Fatalf("history page: %d %s", r.status, r.body)
		}
		var page ports.ListPermissionRequestsResponse
		if err := json.Unmarshal(r.body, &page); err != nil {
			t.Fatalf("decode: %v", err)
		}
		for _, item := range page.Requests {
			seen[item.ID] = true
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	if len(seen) != 2 || cursor != "" {
		t.Fatalf("history paged %d requests, last cursor %q; want both and no cursor", len(seen), cursor)
	}
}
