//go:build integration

package hosttest

import (
	"net/http"
	"testing"
)

// Printed reads what one document prints, as the JSON the page lays out.
func (f HTTPFixture) Printed(t *testing.T, token, path string) string {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/documents/"+path, token, nil)
	f.WantStatus(t, "print "+path, r, http.StatusOK)
	return string(r.Body)
}
