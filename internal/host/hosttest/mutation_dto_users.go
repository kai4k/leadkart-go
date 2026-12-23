//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) UserDto(t *testing.T, token, id string) ports.UserDto {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+id, token, nil)
	var dto ports.UserDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil {
		t.Fatalf("get user %s: %d %s", id, r.Status, r.Body)
	}
	return dto
}

// wantUserBody checks status and that the body equals the GET's, byte for byte.
func (f HTTPFixture) WantUserBody(t *testing.T, label string, r HttpResp, wantStatus int, token, id string) ports.UserDto {
	t.Helper()
	if r.Status != wantStatus {
		t.Fatalf("%s: %d %s, want %d", label, r.Status, r.Body, wantStatus)
	}
	var got ports.UserDto
	if err := json.Unmarshal(r.Body, &got); err != nil || got.MembershipID != id {
		t.Fatalf("%s: body %s is not the user %s (%v)", label, r.Body, id, err)
	}
	if want := mustJSON(t, f.UserDto(t, token, id)); mustJSON(t, got) != want {
		t.Errorf("%s: body differs from GET\n got  %s\n want %s", label, mustJSON(t, got), want)
	}
	return got
}
