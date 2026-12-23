//go:build integration

package hosttest

import (
	"encoding/json"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// wantRoleBody decodes a role-write answer, checks the status and that the body is
// exactly what the GET returns afterwards.
func (f HTTPFixture) WantRoleBody(t *testing.T, label string, r HttpResp, wantStatus int, token, id string) ports.RoleDto {
	t.Helper()
	if r.Status != wantStatus {
		t.Fatalf("%s: %d %s, want %d", label, r.Status, r.Body, wantStatus)
	}
	var got ports.RoleDto
	if err := json.Unmarshal(r.Body, &got); err != nil || got.ID != id {
		t.Fatalf("%s: body %s is not the role %s (%v)", label, r.Body, id, err)
	}
	want := f.RoleDto(t, token, id)
	// member_count follows the CALLER's roster right (C4-1): the write is made by the platform operator,
	// the GET by the company's owner, so the count may differ in presence; every other field is the same.
	want.MemberCount, got.MemberCount = nil, nil
	if gb, _ := json.Marshal(got); string(gb) != mustJSON(t, want) {
		t.Errorf("%s: body differs from GET\n got  %s\n want %s", label, gb, mustJSON(t, want))
	}
	return got
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}
