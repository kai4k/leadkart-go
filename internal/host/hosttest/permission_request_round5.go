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

func (f HTTPFixture) RequestElevationFor(t *testing.T, token, perm string, days int) (HttpResp, string) {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests", token,
		ports.CreatePermissionRequestRequest{Permission: perm, Reason: ElevationReason, DurationDays: days})
	var out ports.CreatePermissionRequestResponse
	if r.Status == http.StatusCreated {
		if err := json.Unmarshal(r.Body, &out); err != nil {
			t.Fatalf("decode request: %v", err)
		}
	}
	return r, out.RequestID
}
