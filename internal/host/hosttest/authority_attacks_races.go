//go:build integration

package hosttest

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// raceRounds is the number of rounds each race runs per execution.
const RaceRounds = 20

// reqFn is one racer: a request issued once the starting gun fires.
type ReqFn func(ctx context.Context) (HttpResp, error)

// call builds a racer.
func (w *AttackWorld) Call(method, path, tok string, body any) ReqFn {
	return func(ctx context.Context) (HttpResp, error) { return w.F.TryDo(ctx, method, path, tok, body, nil) }
}

// staffReactivates builds a racer that reactivates a member through a fresh LeadKart operator's
// scope on the company (the operator is minted now, the request fires with the race). A
// reactivation spends the acting person's reset budget, so a race of many rounds never reuses one.
func (w *AttackWorld) StaffReactivates(t *testing.T, tenantID, membershipID string) ReqFn {
	t.Helper()
	op := w.F.StaffOperator(t)
	return func(ctx context.Context) (HttpResp, error) {
		return w.F.TryDo(ctx, http.MethodPost, "/api/v1/users/"+membershipID+"/reactivate", op, nil, ScopeHdr(tenantID))
	}
}

// raceOnce fires every racer at the same instant and returns the responses in order.
func (w *AttackWorld) RaceOnce(t *testing.T, racers ...ReqFn) []HttpResp {
	t.Helper()
	res := make([]HttpResp, len(racers))
	errs := make([]error, len(racers))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, fn := range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res[i], errs[i] = fn(t.Context())
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("racer %d: %v", i, err)
		}
	}
	return res
}

// relogin refreshes a persona's token (its stamp may have rotated).
func (w *AttackWorld) Relogin(t *testing.T, key string) {
	t.Helper()
	// the stamp cache may still hold the person's previous stamp: evict it as the cascade would
	if key == "owner" {
		w.F.EvictStamp(t, w.Owner.PersonID)
	} else {
		w.F.EvictStamp(t, w.Who[key].PersonID)
	}
	if key == "owner" {
		w.Owner.AccessToken = w.F.LoginToken(t, w.Owner.Email, w.Owner.Password)
		return
	}
	p := w.Who[key]
	p.tok = w.F.LoginToken(t, p.Email, p.Password)
}

// userByID finds a member in a list.
func userByID(users []ports.UserDto, id string) (ports.UserDto, bool) {
	for _, u := range users {
		if u.MembershipID == id {
			return u, true
		}
	}
	return ports.UserDto{}, false
}

// checkInvariants asserts the tenant-wide invariants as the (never raced) Office
// Administrator sees them: at least one active owner; no assignment to a role that
// no longer exists; no reporting cycle; every manager strictly senior to the report.
func (w *AttackWorld) CheckInvariants(t *testing.T, when string) {
	t.Helper()
	users := w.ListUsers(t, w.Tok(t, "office"))
	rr := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/roles?status=all", w.Tok(t, "office"), nil)
	var roles ports.ListRolesResponse
	if rr.Status != http.StatusOK || json.Unmarshal(rr.Body, &roles) != nil {
		t.Fatalf("%s: list roles: %d %s", when, rr.Status, rr.Body)
	}
	level := map[string]int{}
	inactive := map[string]bool{}
	for _, r := range roles.Roles {
		level[r.ID] = r.HierarchyLevel
		inactive[r.ID] = !r.IsActive
	}
	rank := func(u ports.UserDto) int {
		best := 99
		for _, id := range u.RoleIDs {
			if l, ok := level[id]; ok {
				best = min(best, l)
			}
		}
		return best
	}
	owners := 0
	for _, u := range users {
		for _, id := range u.RoleIDs {
			if _, ok := level[id]; !ok {
				t.Errorf("%s: member %s holds role %s, which no longer exists", when, u.MembershipID, id)
			}
			// ADR 0073: a role goes inactive only with no active holder, and an inactive role takes
			// no new holder, so an ACTIVE member never holds an inactive role through a race.
			if inactive[id] && u.Status == "active" {
				t.Errorf("%s: active member %s holds the inactive role %s", when, u.MembershipID, id)
			}
		}
		if u.Status == "active" && slices.Contains(u.RoleIDs, w.Roles[role.SystemRoles.Tenant.CompanyOwner]) {
			owners++
		}
		if u.ReportsTo == "" {
			continue
		}
		mgr, ok := userByID(users, u.ReportsTo)
		if !ok {
			continue // an inactive manager is not listed
		}
		if rank(mgr) >= rank(u) {
			t.Errorf("%s: member %s (rank %d) reports to %s (rank %d): the manager is not strictly senior", when, u.MembershipID, rank(u), mgr.MembershipID, rank(mgr))
		}
		// a cycle: walk up at most len(users) steps
		cur, steps := u, 0
		for cur.ReportsTo != "" && steps <= len(users) {
			next, ok := userByID(users, cur.ReportsTo)
			if !ok {
				break
			}
			cur = next
			steps++
		}
		if steps > len(users) {
			t.Errorf("%s: the reporting chain of %s loops", when, u.MembershipID)
		}
	}
	if owners < 1 {
		t.Errorf("%s: the tenant has no active owner", when)
	}
}

// onlyStatuses fails when a response is not one of the statuses allowed.
func OnlyStatuses(t *testing.T, what string, r HttpResp, allowed ...int) {
	t.Helper()
	if !slices.Contains(allowed, r.Status) {
		t.Errorf("%s: %d %s, want one of %v", what, r.Status, r.Body, allowed)
	}
}

// repairOwner puts an owner (the persona key) back to active with the Company Owner role. An
// owner's reactivation is LeadKart staff's and issues a fresh temporary password (re-review 2
// RR2-C1): the persona's next relogin uses it.
func (w *AttackWorld) RepairOwner(t *testing.T, healthyTok, key string, u ports.UserDto, ownerRole string) {
	t.Helper()
	if u.Status != "active" {
		temp := w.F.StaffReactivate(t, w.Owner.TenantID, u.MembershipID)
		if key == "owner" {
			w.Owner.Password = temp
		} else {
			w.Who[key].Password = temp
		}
	}
	if !slices.Contains(u.RoleIDs, ownerRole) {
		w.F.AssignRole(t, healthyTok, u.MembershipID, ownerRole)
	}
}
