//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) ApproverQueue(t *testing.T, token string) ports.ListPermissionRequestsResponse {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests?role=approver&page_size=100", token, nil)
	var out ports.ListPermissionRequestsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil {
		t.Fatalf("approver queue: %d %s", r.Status, r.Body)
	}
	return out
}
