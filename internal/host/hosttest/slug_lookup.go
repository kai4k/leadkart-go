//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) TenantsBySlug(t *testing.T, tok, slug string) (HttpResp, []ports.TenantDto) {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/tenants?slug="+slug, tok, nil)
	var lr ports.ListTenantsResponse
	if r.Status == http.StatusOK {
		if err := json.Unmarshal(r.Body, &lr); err != nil {
			t.Fatalf("decode list by slug: %v (%s)", err, r.Body)
		}
	}
	return r, lr.Tenants
}
