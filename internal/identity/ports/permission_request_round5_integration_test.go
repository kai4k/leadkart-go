//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Hierarchy round 5, commit 2 (ADR 0069): the approver queue says what the
// caller can approve; an approval never outlives the approver's own grant;
// concurrent approvals for one requester all land.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_ApproverQueue_CanApproveIsWhatApproveAnswers(t *testing.T) {
	t.Parallel()
	w := hosttest.NewPRHTTP(t)
	f := w.F
	p := permission.IdentityPermissions
	e, eTok := w.Exec(t)
	// held by the Team Lead (approvable) and not held (listed, but not approvable)
	for _, perm := range []string{p.Tasks.WorkItems.Reassign, p.Users.UpdatePermissions, p.Users.Update} { // Users.Update, not Users.Create: owner ruling 2026-11-21 (create is admin-tier-only and cannot be requested below the tier)
		if sub, _ := f.RequestElevation(t, eTok, perm); sub.Status != http.StatusCreated {
			t.Fatalf("submit %s: %d %s", perm, sub.Status, sub.Body)
		}
	}
	q := f.ApproverQueue(t, w.TlTok)
	if len(q.Requests) != 3 {
		t.Fatalf("the Team Lead's queue holds %d requests, want 3", len(q.Requests))
	}
	var yes, no int
	for _, it := range q.Requests {
		if it.CanApprove == nil {
			t.Fatalf("queue item %s has no can_approve", it.Permission)
		}
		r := w.Decide(t, "approve", w.TlTok, it.ID)
		if *it.CanApprove {
			yes++
			if r.Status != http.StatusOK {
				t.Errorf("%s: can_approve true but approve answered %d %s", it.Permission, r.Status, r.Body)
			}
		} else {
			no++
			f.WantForbidden(t, it.Permission+": can_approve false", r, http.StatusForbidden, "grant_exceeds_authority")
		}
	}
	if yes != 1 || no != 2 {
		t.Errorf("approvable %d, not approvable %d; want 1 and 2", yes, no)
	}

	// The own-requests list carries no can_approve; the executive's queue is empty.
	// The approvals above ended the executive's old token (stamp evicted at commit).
	eTok = f.LoginToken(t, e.Email, e.Password)
	mine := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests", eTok, nil)
	var own ports.ListPermissionRequestsResponse
	if err := json.Unmarshal(mine.Body, &own); err != nil || len(own.Requests) == 0 || own.Requests[0].CanApprove != nil {
		t.Errorf("own requests: %d %s, want items without can_approve", mine.Status, mine.Body)
	}
	if got := f.ApproverQueue(t, eTok); len(got.Requests) != 0 {
		t.Errorf("an executive's approver queue holds %d requests, want 0", len(got.Requests))
	}
}

// TestHTTP_PermissionRequests_ApprovalNeverOutlivesTheApproversGrant: the Team
// Lead holds crm.leads.assign only through a 3-day approved override; the grant
// they approve for a report expires no later.
func TestHTTP_PermissionRequests_ApprovalNeverOutlivesTheApproversGrant(t *testing.T) {
	t.Parallel()
	w := hosttest.NewPRHTTP(t)
	f := w.F
	// a name the Team Lead role does not hold (it holds crm.leads.assign since ADR 0076, which would
	// make the approver's hold durable and the cap moot)
	assign := permission.IdentityPermissions.Inventory.Stock.Read
	// the owner approves the Team Lead's own request for 3 days (day-to-day name: approved without holding it)
	sub, tlReq := f.RequestElevationFor(t, w.TlTok, assign, 3)
	if sub.Status != http.StatusCreated {
		t.Fatalf("Team Lead requests %s: %d %s", assign, sub.Status, sub.Body)
	}
	if r := w.Decide(t, "approve", w.Owner.AccessToken, tlReq); r.Status != http.StatusOK {
		t.Fatalf("owner approves the Team Lead's request: %d %s", r.Status, r.Body)
	}
	f.EvictStamp(t, w.Tl.PersonID)
	w.TlTok = f.LoginToken(t, w.Tl.Email, w.Tl.Password)

	_, eTok := w.Exec(t)
	sub, reqID := f.RequestElevationFor(t, eTok, assign, 90)
	if sub.Status != http.StatusCreated {
		t.Fatalf("exec requests %s for 90 days: %d %s", assign, sub.Status, sub.Body)
	}
	if r := w.Decide(t, "approve", w.TlTok, reqID); r.Status != http.StatusOK {
		t.Fatalf("Team Lead approves: %d %s", r.Status, r.Body)
	}
	get := func(id string) ports.PermissionRequestDto {
		var dto ports.PermissionRequestDto
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+id, w.Owner.AccessToken, nil)
		if err := json.Unmarshal(r.Body, &dto); err != nil || r.Status != http.StatusOK {
			t.Fatalf("get request %s: %d %s", id, r.Status, r.Body)
		}
		return dto
	}
	approver, report := get(tlReq), get(reqID)
	if report.ExpiresAt.IsZero() || approver.ExpiresAt.IsZero() {
		t.Fatalf("missing expiry: approver %v, report %v", approver.ExpiresAt, report.ExpiresAt)
	}
	if report.ExpiresAt.After(approver.ExpiresAt) {
		t.Errorf("the report's grant expires %v, after the approver's own %v", report.ExpiresAt, approver.ExpiresAt)
	}
	if report.ExpiresAt.After(time.Now().Add(4 * 24 * time.Hour)) {
		t.Errorf("the 90-day request was approved until %v", report.ExpiresAt)
	}
}

// TestHTTP_PermissionRequests_ConcurrentApprovalsForOneRequesterAllLand: two
// approvals for ONE requester with DIFFERENT permissions, at once, many times:
// both grants are present afterwards (each approval writes on the row as it is
// when it takes the lock, never on a stale copy).
func TestHTTP_PermissionRequests_ConcurrentApprovalsForOneRequesterAllLand(t *testing.T) {
	t.Parallel()
	w := hosttest.NewPRHTTP(t)
	f := w.F
	p := permission.IdentityPermissions
	names := []string{p.Tasks.WorkItems.Reassign, p.Tasks.WorkItems.Manage}
	for round := range 10 {
		e, eTok := w.Exec(t)
		ids := make([]string, len(names))
		for i, n := range names {
			sub, id := f.RequestElevation(t, eTok, n)
			if sub.Status != http.StatusCreated {
				t.Fatalf("round %d: submit %s: %d %s", round, n, sub.Status, sub.Body)
			}
			ids[i] = id
		}
		var wg sync.WaitGroup
		results := make([]hosttest.HttpResp, len(ids))
		start := make(chan struct{})
		for i := range ids {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				results[i] = w.Decide(t, "approve", w.TlTok, ids[i])
			}()
		}
		close(start)
		wg.Wait()
		for i, r := range results {
			if r.Status != http.StatusOK {
				t.Fatalf("round %d: approve %s: %d %s", round, names[i], r.Status, r.Body)
			}
		}
		f.EvictStamp(t, e.PersonID)
		perms, _ := hosttest.TokenClaims(t, f.LoginToken(t, e.Email, e.Password))["permission"].([]any)
		for _, n := range names {
			if !slices.Contains(perms, any(n)) {
				t.Fatalf("round %d: the requester lost the grant of %s; token carries %v", round, n, perms)
			}
		}
	}
}
