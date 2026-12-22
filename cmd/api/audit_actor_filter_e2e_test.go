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

package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestE2E_Audit_TenantFeedFiltersByActorAndTime(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureWithCascade(t, time.Now)
	owner := f.registerAndLogin(t, "auditactor")
	exec := f.createMember(t, owner, "auditactor-x")
	f.assignRole(t, owner.AccessToken, exec.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	execTok := f.loginToken(t, exec.email, exec.password)

	// the member does something audited, then leaves
	if r := f.authedJSON(t, http.MethodPatch, "/api/v1/users/"+exec.membershipID+"/profile", execTok,
		ports.UpdateUserProfileRequest{Designation: "Field rep", Department: "Sales", StatusMessage: ""}); r.status != http.StatusOK {
		t.Fatalf("profile update: %d %s", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+exec.membershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.status, r.body)
	}

	feed := func(tok string, params url.Values) (ports.ListAuditEventsResponse, httpResp) {
		t.Helper()
		params.Set("page_size", "200")
		r := f.authedJSON(t, http.MethodGet, "/api/v1/tenants/"+owner.TenantID+"/audit/events?"+params.Encode(), tok, nil)
		var out ports.ListAuditEventsResponse
		if r.status == http.StatusOK && json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("decode: %s", r.body)
		}
		return out, r
	}

	// the leaver's trail, for an Administrator-tier reader (here the owner); async: poll until the row lands
	deadline := time.Now().Add(20 * time.Second)
	var mine ports.ListAuditEventsResponse
	// arch-test:wait-justified — bounded poll for the async forwarder -> router -> audit write
	for time.Now().Before(deadline) {
		var r httpResp
		mine, r = feed(owner.AccessToken, url.Values{"actor": {exec.membershipID}})
		if r.status != http.StatusOK {
			t.Fatalf("feed by actor: %d %s", r.status, r.body)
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
		if ev.ActorID != exec.personID {
			t.Errorf("event %s %s by %q in the leaver's trail, want only %s", ev.ID, ev.Action, ev.ActorID, exec.personID)
		}
	}

	// the owner's trail holds the owner's actions and none of the leaver's
	ownerTrail, r := feed(owner.AccessToken, url.Values{"actor": {owner.MembershipID}})
	if r.status != http.StatusOK || len(ownerTrail.Events) == 0 {
		t.Fatalf("owner trail: %d %s, want the owner's own actions", r.status, r.body)
	}
	for _, ev := range ownerTrail.Events {
		if ev.ActorID != owner.PersonID {
			t.Errorf("event %s by %q in the owner's trail, want only %s", ev.Action, ev.ActorID, owner.PersonID)
		}
	}

	// time: the whole feed lies between a past instant and a future one, and not outside it
	now := time.Now().UTC()
	if in, r := feed(owner.AccessToken, url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}); r.status != http.StatusOK || len(in.Events) == 0 {
		t.Errorf("a window around now: %d %s, want rows", r.status, r.body)
	}
	if out, r := feed(owner.AccessToken, url.Values{"from": {now.Add(time.Hour).Format(time.RFC3339)}}); r.status != http.StatusOK || len(out.Events) != 0 {
		t.Errorf("from in the future: %d %s, want an empty page", r.status, r.body)
	}
	if out, r := feed(owner.AccessToken, url.Values{"to": {now.Add(-time.Hour).Format(time.RFC3339)}}); r.status != http.StatusOK || len(out.Events) != 0 {
		t.Errorf("to in the past: %d %s, want an empty page", r.status, r.body)
	}

	// an actor that is not the company's matches nothing; a malformed filter is 400; a member below the tier is 403
	if out, r := feed(owner.AccessToken, url.Values{"actor": {"00000000-0000-7000-8000-00000000dead"}}); r.status != http.StatusOK || len(out.Events) != 0 {
		t.Errorf("unknown actor: %d %s, want an empty page", r.status, r.body)
	}
	other := f.registerAndLogin(t, "auditactor2")
	if out, r := feed(owner.AccessToken, url.Values{"actor": {other.MembershipID}}); r.status != http.StatusOK || len(out.Events) != 0 {
		t.Errorf("a member of another company: %d %s, want an empty page", r.status, r.body)
	}
	for _, v := range []url.Values{{"actor": {"nope"}}, {"from": {"yesterday"}}, {"to": {"2026-13-45"}}} {
		if _, r := feed(owner.AccessToken, v); r.status != http.StatusBadRequest || errCodeOf(r) != "invalid_filter" {
			t.Errorf("%v: %d %s, want 400 invalid_filter", v, r.status, r.body)
		}
	}
	if _, r := feed(execTok, url.Values{"actor": {owner.MembershipID}}); r.status != http.StatusForbidden && r.status != http.StatusUnauthorized {
		t.Errorf("a member below the Administrator tier: %d %s, want 403 (a deactivated member is out: 401)", r.status, r.body)
	}
}
