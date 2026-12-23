//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().
//
// arch-test:no-synctest — the expiry is decided on the injected clock (wall time
// plus an offset the test advances by hand); the requests cross HTTP and Postgres.

// End-to-end tests for the precondition of PATCH .../permission-overrides
// (identity fix round 2, I1): a save carries the overrides_version of the read it
// was made from and is refused, with nothing written, when the member's live
// overrides are no longer that state.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func grantedNames(u ports.UserDto) []string {
	out := []string{}
	for _, g := range u.PermissionOverrides.Granted {
		out = append(out, g.Name)
	}
	return out
}

func expiryOf(u ports.UserDto, name string) (time.Time, bool) {
	for _, g := range u.PermissionOverrides.Granted {
		if g.Name == name {
			return g.ExpiresAt, true
		}
	}
	return time.Time{}, false
}

// The two ways the review found a form older than the stored overrides silently
// changing access, each end to end, plus the saves that must still work.
//
//   - B, the approval erased: the admin opens the form, a permission request is
//     approved, the admin saves. The save answers 409 and the approved grant stays.
//   - A, the expiry dropped: a time-bound grant is live when the form opens and has
//     expired when it is saved. The form re-sends the name; the save answers 409 and
//     the grant is NOT stored permanent.
func TestHTTP_Overrides_AStaleFormCannotChangeAccess(t *testing.T) {
	t.Parallel()
	clock := &hosttest.WallClock{}
	f := hosttest.NewHTTPFixtureAt(t, clock.Now)
	owner := f.RegisterAndLogin(t, "ovver")
	p := permission.IdentityPermissions
	timedPerm, otherPerm := p.Inventory.Catalog.Manage, p.Tasks.WorkItems.Read
	exec := f.CreateMember(t, owner, "exec")
	own := owner.AccessToken
	f.AssignRole(t, own, exec.MembershipID, f.RoleIDByName(t, own, role.SystemRoles.Tenant.SalesExecutive))
	path := "/api/v1/users/" + exec.MembershipID + "/permission-overrides"
	save := func(tok string, granted []string, version string) hosttest.HttpResp {
		t.Helper()
		return f.AuthedJSON(t, http.MethodPatch, path, tok, ports.ReplaceUserPermissionOverridesRequest{Granted: granted, Revoked: []string{}, OverridesVersion: version})
	}
	mustConflict := func(what string, r hosttest.HttpResp) {
		t.Helper()
		if r.Status != http.StatusConflict || hosttest.DecodeError(t, r.Body).Error != ports.ErrCodeOverridesChanged {
			t.Fatalf("%s: %d %s, want 409 %s", what, r.Status, r.Body, ports.ErrCodeOverridesChanged)
		}
	}

	// ----- B: an approval lands after the form opened ------------------------
	opened := f.GetUser(t, own, exec.MembershipID)
	if opened.PermissionOverrides == nil || opened.OverridesVersion == "" || len(opened.PermissionOverrides.Granted) != 0 {
		t.Fatalf("the form opens on %+v version %q, want empty overrides and a version", opened.PermissionOverrides, opened.OverridesVersion)
	}
	sub, reqID := f.RequestElevationFor(t, f.LoginToken(t, exec.Email, exec.Password), timedPerm, 1)
	if sub.Status != http.StatusCreated {
		t.Fatalf("submit: %d %s", sub.Status, sub.Body)
	}
	if r := f.ApproveRequest(t, own, reqID); r.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", r.Status, r.Body)
	}
	mustConflict("B: a save from the form opened before the approval", save(own, []string{otherPerm}, opened.OverridesVersion))
	afterB := f.GetUser(t, own, exec.MembershipID)
	expires, ok := expiryOf(afterB, timedPerm)
	if !ok || expires.IsZero() || len(afterB.PermissionOverrides.Granted) != 1 {
		t.Fatalf("B: overrides after the refused save = %+v, want only the approved %s with its expiry (the save must not erase it)", afterB.PermissionOverrides.Granted, timedPerm)
	}
	if afterB.OverridesVersion == opened.OverridesVersion {
		t.Fatal("B: the version did not change when the approval landed")
	}

	// a save from the fresh read works, and the re-sent time-bound grant keeps its expiry
	if r := save(own, append(grantedNames(afterB), otherPerm), afterB.OverridesVersion); r.Status != http.StatusOK {
		t.Fatalf("a save with the version of a fresh read: %d %s, want 200", r.Status, r.Body)
	}
	live := f.GetUser(t, own, exec.MembershipID)
	if got, _ := expiryOf(live, timedPerm); !got.Equal(expires) {
		t.Fatalf("the re-sent time-bound grant expires %v after the save, want its original %v", got, expires)
	}
	if got, ok := expiryOf(live, otherPerm); !ok || !got.IsZero() {
		t.Fatalf("the new grant %s is %v / present=%v, want a permanent grant", otherPerm, got, ok)
	}

	// a body with no version is refused before anything is decided
	r := f.AuthedJSON(t, http.MethodPatch, path, own, map[string]any{"granted": grantedNames(live), "revoked": []string{}})
	if e := hosttest.DecodeError(t, r.Body); r.Status != http.StatusBadRequest || e.Error != ports.ErrCodeInvalidBody || !slices.Equal(e.Errors["overrides_version"], []string{"required"}) {
		t.Fatalf("a save without overrides_version: %d %s, want 400 invalid_body with errors.overrides_version = [required]", r.Status, r.Body)
	}

	// ----- A: the time-bound grant expires after the form opened --------------
	// `live` is the form: it lists the time-bound grant, which is live now.
	clock.Advance(25 * time.Hour) // the one-day grant has expired
	own = f.LoginToken(t, owner.Email, owner.Password)
	mustConflict("A: a save re-sending a grant that expired after the form opened", save(own, grantedNames(live), live.OverridesVersion))
	stored := f.StoredGrants(t, owner.TenantID, exec.MembershipID)
	if got, ok := stored[timedPerm]; !ok || got.IsZero() || !got.Equal(expires) {
		t.Fatalf("A: the stored grant of %s is %v (present=%v), want its original expiry %v: a stale form must never make it permanent", timedPerm, got, ok, expires)
	}
	afterA := f.GetUser(t, own, exec.MembershipID)
	if _, listed := expiryOf(afterA, timedPerm); listed || afterA.OverridesVersion == live.OverridesVersion {
		t.Fatalf("A: the read after the expiry lists %+v with version %q (the form's was %q), want the expired grant gone and a new version", afterA.PermissionOverrides.Granted, afterA.OverridesVersion, live.OverridesVersion)
	}
	// the admin looks again and saves what is there now
	if r := save(own, grantedNames(afterA), afterA.OverridesVersion); r.Status != http.StatusOK {
		t.Fatalf("A: a save from the read after the expiry: %d %s, want 200", r.Status, r.Body)
	}
}

// The version is a precondition, not a credential: a caller who may not act on
// the member is refused by rank whatever version they send, and the overrides
// version is on the read only for callers shown the overrides.
func TestHTTP_Overrides_TheVersionIsShownAndCheckedOnlyForThoseWhoMayChangeThem(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "ovrank")
	p := permission.IdentityPermissions
	own := owner.AccessToken
	execRole := f.RoleIDByName(t, own, role.SystemRoles.Tenant.SalesExecutive)
	exec, peer := f.CreateMember(t, owner, "exec"), f.CreateMember(t, owner, "peer")
	f.AssignRole(t, own, exec.MembershipID, execRole)
	f.AssignRole(t, own, peer.MembershipID, execRole)
	// the peer holds the route's permission but does not outrank the member
	f.GrantOverrides(t, own, peer.MembershipID, []string{p.Users.View, p.Users.UpdatePermissions}, nil)
	peerTok := f.LoginToken(t, peer.Email, peer.Password)

	current := f.OverridesVersion(t, own, exec.MembershipID)
	var raw map[string]json.RawMessage
	g := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+exec.MembershipID, peerTok, nil)
	if err := json.Unmarshal(g.Body, &raw); err != nil || g.Status != http.StatusOK {
		t.Fatalf("the peer reads the member: %d %s (%v)", g.Status, g.Body, err)
	}
	for _, k := range []string{"permission_overrides", "overrides_version"} {
		if _, shown := raw[k]; shown {
			t.Errorf("a peer is shown %s: %s", k, g.Body)
		}
	}
	for _, v := range []string{current, "ov1-a-guess"} {
		r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+exec.MembershipID+"/permission-overrides", peerTok,
			ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{}, OverridesVersion: v})
		if r.Status != http.StatusForbidden || hosttest.DecodeError(t, r.Body).Error != "insufficient_rank" {
			t.Errorf("a peer saving with version %q: %d %s, want 403 insufficient_rank (the same answer whether or not the version is right)", v, r.Status, r.Body)
		}
	}
	if got := f.OverridesVersion(t, own, exec.MembershipID); got != current {
		t.Errorf("the refused saves changed the member's overrides version: %q -> %q", current, got)
	}
}
