//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"
)

// stateOf reads a quotation or order as the owner and returns its state.
func (f HTTPFixture) StateOf(t *testing.T, ownerTok, path string) string {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, path, ownerTok, nil)
	var v struct {
		State string `json:"state"`
	}
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &v) != nil {
		t.Fatalf("GET %s: %d %s", path, r.Status, r.Body)
	}
	return v.State
}
