//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) RawLogin(t *testing.T, email, password string) ports.LoginResponse {
	t.Helper()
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
