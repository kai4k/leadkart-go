//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) Activate(t *testing.T, token string, req ports.ActivateUsersRequest) HttpResp {
	t.Helper()
	return f.AuthedJSON(t, http.MethodPost, "/api/v1/users/activations", token, req)
}

// activatedOne activates membershipID alone and answers its entry.
func (f HTTPFixture) ActivatedOne(t *testing.T, token, membershipID string) ports.ActivatedUserDto {
	t.Helper()
	r := f.Activate(t, token, ports.ActivateUsersRequest{MembershipIDs: []string{membershipID}})
	f.WantStatus(t, "activate", r, http.StatusOK)
	if cc := r.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q, want no-store", cc)
	}
	got := DecodeInto[ports.ActivateUsersResponse](t, r.Body)
	if len(got.Activated) != 1 || len(got.Skipped) != 0 || got.Activated[0].MembershipID != membershipID {
		t.Fatalf("activation answer %s, want %s activated alone", r.Body, membershipID)
	}
	return got.Activated[0]
}
