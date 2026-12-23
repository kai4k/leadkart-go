//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(); the poll
// is bounded by its own deadline.
//
// arch-test:no-synctest — the audit row is written by the router after the forwarder
// publishes; synctest cannot model that path.

// ADR 0076 A3, L-14: "everything X did in this company" is the company feed filtered by actor. It
// works for a member who has left, is readable by the Administrator tier and Owner, and refused
// to a member below it; from and to narrow it by time.

package ports_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_Audit_TenantFeedFiltersByActorAndTime(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureWithCascade(t, time.Now)
	owner := f.RegisterAndLogin(t, "auditactor")
	exec := f.CreateMember(t, owner, "auditactor-x")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	execTok := f.LoginToken(t, exec.Email, exec.Password)

	// the member does something audited, then leaves
	if r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+exec.MembershipID+"/profile", execTok,
		ports.UpdateUserProfileRequest{Designation: "Field rep", Department: "Sales", StatusMessage: ""}); r.Status != http.StatusOK {
		t.Fatalf("profile update: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+exec.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}

	feed := func(tok string, params url.Values) (ports.ListAuditEventsResponse, hosttest.HttpResp) {
		t.Helper()
		params.Set("page_size", "200")
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/tenants/"+owner.TenantID+"/audit/events?"+params.Encode(), tok, nil)
		var out ports.ListAuditEventsResponse
		if r.Status == http.StatusOK && json.Unmarshal(r.Body, &out) != nil {
			t.Fatalf("decode: %s", r.Body)
		}
		return out, r
	}

	// the leaver's trail, for an Administrator-tier reader (here the owner); async: poll until the row lands
	deadline := time.Now().Add(20 * time.Second)
	var mine ports.ListAuditEventsResponse
	// arch-test:wait-justified — bounded poll for the async forwarder -> router -> audit write
	for time.Now().Before(deadline) {
		var r hosttest.HttpResp
		mine, r = feed(owner.AccessToken, url.Values{"actor": {exec.MembershipID}})
		if r.Status != http.StatusOK {
			t.Fatalf("feed by actor: %d %s", r.Status, r.Body)
		}
		if len(mine.Events) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond) // arch-test:wait-justified — bounded poll for the async audit write
	}
	if len(mine.Events) == 0 {
		t.Fatal("the leaver's own audited action never appeared in their trail")
	}
	for _, ev := range mine.Events {
		if ev.ActorID != exec.PersonID {
			t.Errorf("event %s %s by %q in the leaver's trail, want only %s", ev.ID, ev.Action, ev.ActorID, exec.PersonID)
		}
	}

	// the owner's trail holds the owner's actions and none of the leaver's
	ownerTrail, r := feed(owner.AccessToken, url.Values{"actor": {owner.MembershipID}})
	if r.Status != http.StatusOK || len(ownerTrail.Events) == 0 {
		t.Fatalf("owner trail: %d %s, want the owner's own actions", r.Status, r.Body)
	}
	for _, ev := range ownerTrail.Events {
		if ev.ActorID != owner.PersonID {
			t.Errorf("event %s by %q in the owner's trail, want only %s", ev.Action, ev.ActorID, owner.PersonID)
		}
	}

	// time: the whole feed lies between a past instant and a future one, and not outside it
	now := time.Now().UTC()
	if in, r := feed(owner.AccessToken, url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}); r.Status != http.StatusOK || len(in.Events) == 0 {
		t.Errorf("a window around now: %d %s, want rows", r.Status, r.Body)
	}
	if out, r := feed(owner.AccessToken, url.Values{"from": {now.Add(time.Hour).Format(time.RFC3339)}}); r.Status != http.StatusOK || len(out.Events) != 0 {
		t.Errorf("from in the future: %d %s, want an empty page", r.Status, r.Body)
	}
	if out, r := feed(owner.AccessToken, url.Values{"to": {now.Add(-time.Hour).Format(time.RFC3339)}}); r.Status != http.StatusOK || len(out.Events) != 0 {
		t.Errorf("to in the past: %d %s, want an empty page", r.Status, r.Body)
	}

	// an actor that is not the company's matches nothing; a malformed filter is 400; a member below the tier is 403
	if out, r := feed(owner.AccessToken, url.Values{"actor": {"00000000-0000-7000-8000-00000000dead"}}); r.Status != http.StatusOK || len(out.Events) != 0 {
		t.Errorf("unknown actor: %d %s, want an empty page", r.Status, r.Body)
	}
	other := f.RegisterAndLogin(t, "auditactor2")
	if out, r := feed(owner.AccessToken, url.Values{"actor": {other.MembershipID}}); r.Status != http.StatusOK || len(out.Events) != 0 {
		t.Errorf("a member of another company: %d %s, want an empty page", r.Status, r.Body)
	}
	for _, v := range []url.Values{{"actor": {"nope"}}, {"from": {"yesterday"}}, {"to": {"2026-13-45"}}} {
		if _, r := feed(owner.AccessToken, v); r.Status != http.StatusBadRequest || hosttest.ErrCodeOf(r) != "invalid_filter" {
			t.Errorf("%v: %d %s, want 400 invalid_filter", v, r.Status, r.Body)
		}
	}
	if _, r := feed(execTok, url.Values{"actor": {owner.MembershipID}}); r.Status != http.StatusForbidden && r.Status != http.StatusUnauthorized {
		t.Errorf("a member below the Administrator tier: %d %s, want 403 (a deactivated member is out: 401)", r.Status, r.Body)
	}
}
