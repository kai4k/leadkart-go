//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// jsonObject decodes a body into a loose map so the test sees exactly what is on the wire.
func JsonObject(t *testing.T, r HttpResp) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("decode %s: %v", r.Body, err)
	}
	return m
}

func (f HTTPFixture) RenameTenant(t *testing.T, tn RegisteredTenant, display string) {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/tenants/"+tn.TenantID+"/profile", tn.AccessToken,
		ports.UpdateTenantProfileRequest{LegalName: display + " Pvt Ltd", DisplayName: display})
	if r.Status != http.StatusOK {
		t.Fatalf("rename tenant to %q: %d %s", display, r.Status, r.Body)
	}
}
