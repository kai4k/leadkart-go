//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) SessionIDs(t *testing.T, token string) []string {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", token, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("list sessions: %d %s", r.Status, r.Body)
	}
	var out ports.ListSessionsResponse
	if err := json.Unmarshal(r.Body, &out); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	var idsOut []string
	for _, s := range out.Sessions {
		idsOut = append(idsOut, s.FamilyID)
	}
	return idsOut
}
