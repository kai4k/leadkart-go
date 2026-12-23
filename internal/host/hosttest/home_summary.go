//go:build integration

package hosttest

import (
	"net/http"
	"testing"
)

func (f HTTPFixture) HomeSummary(t *testing.T, tok, kind string) (int, []byte) {
	t.Helper()
	r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/home/summary?kind="+kind, tok, nil, nil)
	return r.Status, r.Body
}
