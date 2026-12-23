//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func ContainsID(ids []string, id string) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

// effectivePermissions is what the caller's token holds right now, from the capabilities read.
func (f HTTPFixture) EffectivePermissions(t *testing.T, token string) []string {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", token, nil)
	var c ports.CapabilitiesDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &c) != nil {
		t.Fatalf("capabilities: %d %s", r.Status, r.Body)
	}
	return c.EffectivePermissions
}
