//go:build integration

package hosttest

import (
	"encoding/json"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) WantStatus(t *testing.T, what string, r HttpResp, status int) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("%s: %d %s, want %d", what, r.Status, r.Body, status)
	}
}

func (f HTTPFixture) RefreshStatus(t *testing.T, refreshToken string) int {
	t.Helper()
	return f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: refreshToken}).Status
}

func DecodeInto[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %T: %v (%s)", out, err, body)
	}
	return out
}
