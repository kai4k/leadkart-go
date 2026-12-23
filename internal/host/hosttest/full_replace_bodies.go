//go:build integration

package hosttest

import (
	"net/http"
	"testing"
)

// readBack serialises everything the endpoints above write.
func (f HTTPFixture) ReadBack(t *testing.T, tok, tenantPath string, membershipIDs ...string) string {
	t.Helper()
	tr := f.AuthedJSON(t, http.MethodGet, tenantPath, tok, nil)
	if tr.Status != http.StatusOK {
		t.Fatalf("read back tenant: %d %s", tr.Status, tr.Body)
	}
	out := string(tr.Body)
	for _, id := range membershipIDs {
		ur := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+id, tok, nil)
		if ur.Status != http.StatusOK {
			t.Fatalf("read back user %s: %d %s", id, ur.Status, ur.Body)
		}
		out += "\n" + string(ur.Body)
	}
	return out
}
