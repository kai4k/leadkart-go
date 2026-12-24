//go:build integration

package hosttest

import (
	"testing"
)

func (r PurchaseRig) As(t *testing.T, tok, method, path string, body any) HttpResp {
	t.Helper()
	return r.F.AuthedJSON(t, method, PurchaseBase+path, tok, body)
}

func WantStatus(t *testing.T, what string, got HttpResp, status int, code string) {
	t.Helper()
	if got.Status != status {
		t.Fatalf("%s: %d %s, want %d %s", what, got.Status, got.Body, status, code)
	}
	if code != "" {
		if c, _ := InvObj(t, got.Body)["error"].(string); c != code {
			t.Fatalf("%s: code %q, want %q (%s)", what, c, code, got.Body)
		}
	}
}
