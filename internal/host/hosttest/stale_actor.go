//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// loginPair logs in and returns the access AND refresh token.
func (f HTTPFixture) LoginPair(t *testing.T, email, password string) ports.LoginResponse {
	t.Helper()
	identitytest.ClearMustChangePassword(t, f.Pool, email)
	resp := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: email, Password: password, DeviceLabel: "http"})
	if resp.Status != http.StatusOK {
		t.Fatalf("login %s: %d %s", email, resp.Status, resp.Body)
	}
	var lr ports.LoginResponse
	if err := json.Unmarshal(resp.Body, &lr); err != nil {
		t.Fatalf("decode login: %v", err)
	}
	return lr
}
