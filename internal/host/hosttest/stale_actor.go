//go:build integration

package hosttest

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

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

// warmStamp makes one authenticated request so the stamp cache holds the
// person's CURRENT stamp: from now on the token is accepted for the cache TTL
// even if the stamp rotates and nothing evicts the cache.
func (f HTTPFixture) WarmStamp(t *testing.T, token string) {
	t.Helper()
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", token, nil); r.Status != http.StatusOK {
		t.Fatalf("warm stamp cache: %d %s", r.Status, r.Body)
	}
}

// tokenClaims decodes the (unverified) payload of a JWT the test just received.
func TokenClaims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", token)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode claims json: %v", err)
	}
	return m
}

// untilStale polls (bounded) until the token's next request answers something
// other than 200, the cascade being asynchronous, and returns that answer.
func (f HTTPFixture) UntilStale(t *testing.T, token string) HttpResp {
	t.Helper()
	deadline := time.Now().Add(InvalidationFastPathBudget)
	var r HttpResp
	// arch-test:wait-justified — bounded poll for the async stamp-cache eviction; the path needs the real forwarder, router and DB.
	for time.Now().Before(deadline) {
		r = f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", token, nil)
		if r.Status != http.StatusOK {
			return r
		}
		time.Sleep(50 * time.Millisecond) // arch-test:wait-justified — poll interval inside a deadline-bounded loop awaiting the async cascade
	}
	return r
}
