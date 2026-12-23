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

func (f HTTPFixture) RequirePasswordChangeRequired(t *testing.T, what, method, path, token string, body any) {
	t.Helper()
	r := f.AuthedJSON(t, method, path, token, body)
	if r.Status != http.StatusForbidden || ErrCodeOf(r) != "password_change_required" {
		t.Errorf("%s: %s %s answered %d %s; want 403 password_change_required", what, method, path, r.Status, r.Body)
	}
	if r.Header.Get("WWW-Authenticate") != "" {
		t.Errorf("%s: a 403 must not carry WWW-Authenticate (the BFF reads 401 + the header as 'refresh')", what)
	}
}
