//go:build integration

package hosttest

import (
	"fmt"
	"net/http"
	"testing"
)

// sameAsGet reports whether r is 200 and its body equals what GET path returns
// now; the reason is returned when it is not.
func (f HTTPFixture) sameAsGet(t *testing.T, r HttpResp, getPath, token string) (bool, string) {
	t.Helper()
	if r.Status != http.StatusOK {
		return false, fmt.Sprintf("%d %s, want 200", r.Status, r.Body)
	}
	g := f.AuthedJSON(t, http.MethodGet, getPath, token, nil)
	if g.Status != http.StatusOK {
		return false, fmt.Sprintf("GET %s: %d %s", getPath, g.Status, g.Body)
	}
	if a, b := canonicalJSON(t, r.Body), canonicalJSON(t, g.Body); a != b {
		return false, "body differs from the GET:\n got  " + a + "\n want " + b
	}
	return true, ""
}

// wantSameAsGet fails the test when [httpFixture.sameAsGet] says no.
func (f HTTPFixture) WantSameAsGet(t *testing.T, label string, r HttpResp, getPath, token string) {
	t.Helper()
	if ok, why := f.sameAsGet(t, r, getPath, token); !ok {
		t.Errorf("%s: %s", label, why)
	}
}

func canonicalJSON(t *testing.T, raw []byte) string {
	t.Helper()
	return mustJSON(t, JsonObject(t, HttpResp{Body: raw}))
}
