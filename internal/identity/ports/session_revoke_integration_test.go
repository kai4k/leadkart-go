//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().

// Final fix round, commit 3: what DELETE /api/v1/auth/sessions/{familyId} really
// answers, so the spec and docs/BFF_API_CHANGES.md match the code.
package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Own session: 204, and 204 again (idempotent for the owner). An unknown id and
// another person's session: 404 session_not_found, the same answer for both (no
// session-id enumeration).
func TestHTTP_RevokeSession_OwnIsIdempotent204_UnknownAndForeignAre404(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "sessrev")
	other := f.RegisterAndLogin(t, "sessrevo")

	mine := f.SessionIDs(t, owner.AccessToken)
	theirs := f.SessionIDs(t, other.AccessToken)
	if len(mine) == 0 || len(theirs) == 0 {
		t.Fatalf("setup: sessions %v / %v", mine, theirs)
	}

	del := func(id string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodDelete, "/api/v1/auth/sessions/"+id, owner.AccessToken, nil)
	}
	other404 := func(label string, r hosttest.HttpResp) {
		t.Helper()
		if r.Status != http.StatusNotFound || hosttest.DecodeError(t, r.Body).Error != ports.ErrCodeSessionNotFound {
			t.Fatalf("%s: %d %s, want 404 session_not_found", label, r.Status, r.Body)
		}
	}

	other404("another person's session", del(theirs[0]))
	unknown := del(ids.NewV7().String())
	other404("an unknown session", unknown)
	if hosttest.SurfaceOf(unknown) != hosttest.SurfaceOf(del(theirs[0])) {
		t.Fatal("an unknown session and another person's session answer differently: session ids can be enumerated")
	}

	// A second sign-in ends the first device (one device per login), whose family is
	// now an own, already-revoked session: revoking it is the idempotent 204, twice,
	// and leaves the current device working.
	current := f.LoginPair(t, owner.Email, owner.Password)
	delAs := func(token, id string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodDelete, "/api/v1/auth/sessions/"+id, token, nil)
	}
	for range 2 {
		if r := delAs(current.AccessToken, mine[0]); r.Status != http.StatusNoContent {
			t.Fatalf("revoke own ended session: %d %s, want the idempotent 204", r.Status, r.Body)
		}
	}
	now := f.SessionIDs(t, current.AccessToken)
	if len(now) != 1 {
		t.Fatalf("sessions after the idempotent revokes = %v, want the current one", now)
	}
	// Revoking the current device ends its access token at once (review PSR-M3).
	if r := delAs(current.AccessToken, now[0]); r.Status != http.StatusNoContent {
		t.Fatalf("revoke this device: %d %s, want 204", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodGet, hosttest.CapabilitiesPath, current.AccessToken, nil); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != "session_replaced" {
		t.Fatalf("this device's token after revoking it: %d %s, want 401 session_replaced", r.Status, r.Body)
	}
	// The other person's session was untouched.
	if st, _ := f.MustRefresh(t, other.RefreshToken); st != http.StatusOK {
		t.Fatalf("another person's session after the probes: refresh %d, want 200", st)
	}
}

// GET /auth/sessions marks the caller's own session (is_current) so the web can label it and
// not offer Revoke on it, and the id comes from the token's family_id claim, never from the
// request. One device at a time: after a second sign-in the list holds that one session,
// marked current, and the first device's token cannot list at all (session_replaced).
func TestHTTP_ListSessions_MarksTheCallersOwnSession(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "sesscur")
	second := f.LoginPair(t, reg.Email, reg.Password)

	list := func(token string) map[string]bool {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", token, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("list sessions: %d %s", r.Status, r.Body)
		}
		var raw struct {
			Sessions []map[string]any `json:"sessions"`
		}
		if err := json.Unmarshal(r.Body, &raw); err != nil {
			t.Fatalf("decode sessions: %v", err)
		}
		out := map[string]bool{}
		for _, s := range raw.Sessions {
			cur, present := s["is_current"].(bool)
			if !present {
				t.Fatalf("session row has no boolean is_current: %v", s)
			}
			out[s["family_id"].(string)] = cur
		}
		return out
	}
	currentOf := func(rows map[string]bool) (cur []string) {
		for id, c := range rows {
			if c {
				cur = append(cur, id)
			}
		}
		return cur
	}

	view := list(second.AccessToken)
	if cur := currentOf(view); len(view) != 1 || len(cur) != 1 {
		t.Fatalf("after the second sign-in: %d sessions, current %v; want the one session, marked current", len(view), cur)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", reg.AccessToken, nil); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != "session_replaced" {
		t.Fatalf("the first device's token: %d %s; want 401 session_replaced", r.Status, r.Body)
	}
}
