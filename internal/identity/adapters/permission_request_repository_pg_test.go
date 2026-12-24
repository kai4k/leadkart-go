//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared
//   pgtest container (per-package); pgxpool internal conn timeouts +
//   package-level `task ci:test:int -timeout=15m` already bound execution.
//
// arch-test:no-synctest - the row-lock test crosses two real Postgres
//   transactions; a virtual clock cannot order a lock wait.
//
//
// SQL-CONTRACT COVERAGE for this file: ListPendingInTenant (the approver
// queue's source, ADR 0069 A6) returns only the tenant's PENDING requests,
// newest first, keyset-paginated, and never another tenant's.

package adapters_test

import (
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
)

// TestPermissionRequestRepository shares one database between its cases, which run one at a time and seed what they read.
func TestPermissionRequestRepository(t *testing.T) {
	t.Parallel()
	repoFixture(t)                                                                 // holds the database from the first case to the last
	t.Run("ListPendingInTenant_PendingOnlyNewestFirstKeyset", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)
		reqs := adapters.NewPermissionRequestRepository(pool, tx)

		tn, other := seedTenant(t, tenants), seedTenant(t, tenants)
		member := func(tid tenancy.ID, email string) memberid.ID {
			p := seedPerson(t, persons, email)
			m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tid, memberid.ID(""), testNow)
			if err != nil {
				t.Fatalf("membership.New: %v", err)
			}
			if err := memberships.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), m); err != nil {
				t.Fatalf("Add membership: %v", err)
			}
			return m.ID()
		}
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		requester := member(tn.ID(), faketest.New(t).Email("queue-a"))
		otherRequester := member(other.ID(), faketest.New(t).Email("queue-b"))

		file := func(tid tenancy.ID, who memberid.ID, perm string, at time.Time) *permissionrequest.Request {
			r, err := permissionrequest.New(permissionrequest.ID(ids.NewV7().String()), tid, who, permission.FromConstant(perm), 7, "needed for the quarterly close", at)
			if err != nil {
				t.Fatalf("permissionrequest.New: %v", err)
			}
			if err := reqs.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), r); err != nil {
				t.Fatalf("Add request: %v", err)
			}
			return r
		}
		p := permission.IdentityPermissions
		oldest := file(tn.ID(), requester, p.Crm.Leads.Read, testNow)
		middle := file(tn.ID(), requester, p.Crm.Leads.ReadAll, testNow.Add(time.Minute))
		newest := file(tn.ID(), requester, p.Crm.Leads.Assign, testNow.Add(2*time.Minute))
		decided := file(tn.ID(), requester, p.Inventory.Stock.Read, testNow.Add(3*time.Minute))
		file(other.ID(), otherRequester, p.Crm.Leads.Read, testNow.Add(4*time.Minute))
		if err := reqs.UpdateByID(ctx, tn.ID(), decided.ID(), func(r *permissionrequest.Request) (bool, error) {
			return true, r.Cancel(testNow.Add(5 * time.Minute))
		}); err != nil {
			t.Fatalf("cancel: %v", err)
		}

		page, err := reqs.ListPendingInTenant(ctx, tn.ID(), newestFirst, 2, pagination.Cursor{})
		if err != nil {
			t.Fatalf("first page: %v", err)
		}
		if len(page.Items) != 2 || page.Items[0].ID() != newest.ID() || page.Items[1].ID() != middle.ID() || !page.HasMore {
			t.Fatalf("first page = %v (has_more %v), want [newest, middle] and more", ids3(page), page.HasMore)
		}
		next, err := reqs.ListPendingInTenant(ctx, tn.ID(), newestFirst, 2, decodeQueueCursor(t, tn.ID(), page.NextCursor))
		if err != nil {
			t.Fatalf("second page: %v", err)
		}
		if len(next.Items) != 1 || next.Items[0].ID() != oldest.ID() || next.HasMore {
			t.Fatalf("second page = %v (has_more %v), want [oldest] and no more", ids3(next), next.HasMore)
		}
		// What a departure cancels: this member's pending requests, never a decided one or another company's.
		mine, err := reqs.GetPendingForMembership(ctx, tn.ID(), requester)
		if err != nil || len(mine) != 3 || mine[0].ID() != newest.ID() || mine[2].ID() != oldest.ID() {
			t.Fatalf("pending for the member = %d, %v; want newest, middle, oldest", len(mine), err)
		}
		if theirs, err := reqs.GetPendingForMembership(ctx, tn.ID(), otherRequester); err != nil || len(theirs) != 0 {
			t.Fatalf("another company's member = %d, %v; want none", len(theirs), err)
		}
		// RLS: the other tenant's scope sees only its own pending request.
		otherCtx := tenancy.WithID(t.Context(), tenancy.ID(other.ID().String()))
		theirs, err := reqs.ListPendingInTenant(otherCtx, other.ID(), newestFirst, 10, pagination.Cursor{})
		if err != nil || len(theirs.Items) != 1 || theirs.Items[0].TenantID() != other.ID() {
			t.Fatalf("other tenant's queue = %v, %v; want exactly its own request", ids3(theirs), err)
		}
	})
	// SQL-contract: reportsTo keeps only the requests of members whose manager is
	// that membership, and (with the zero id) the whole tenant is listed; the
	// filter is in the query, so a window is never spent on other members' requests.
	t.Run("ListPendingInTenant_ReportsToFilter", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)
		reqs := adapters.NewPermissionRequestRepository(pool, tx)
		tn := seedTenant(t, tenants)
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		member := func(email string, manager memberid.ID) memberid.ID {
			pe := seedPerson(t, persons, email)
			m, err := membership.New(memberid.ID(ids.NewV7().String()), pe.ID(), tn.ID(), "", testNow)
			if err != nil {
				t.Fatalf("membership.New: %v", err)
			}
			if err := memberships.Add(ctx, m); err != nil {
				t.Fatalf("Add membership: %v", err)
			}
			if manager != "" {
				if err := memberships.UpdateByID(ctx, tn.ID(), m.ID(), func(mm *membership.Membership) (bool, error) {
					return true, mm.AssignManager(manager, testNow)
				}); err != nil {
					t.Fatalf("assign manager: %v", err)
				}
			}
			return m.ID()
		}
		boss := member(faketest.New(t).Email("rt-boss"), "")
		mine := member(faketest.New(t).Email("rt-mine"), boss)
		stranger := member(faketest.New(t).Email("rt-stranger"), "")
		file := func(who memberid.ID, at time.Time) *permissionrequest.Request {
			r, err := permissionrequest.New(permissionrequest.ID(ids.NewV7().String()), tn.ID(), who, permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Read), 7, "needed for the quarterly close", at)
			if err != nil {
				t.Fatalf("permissionrequest.New: %v", err)
			}
			if err := reqs.Add(ctx, r); err != nil {
				t.Fatalf("Add request: %v", err)
			}
			return r
		}
		want := file(mine, testNow)
		file(stranger, testNow.Add(time.Minute))

		got, err := reqs.ListPendingInTenant(ctx, tn.ID(), reportsOf(boss), 10, pagination.Cursor{})
		if err != nil || len(got.Items) != 1 || got.Items[0].ID() != want.ID() {
			t.Fatalf("boss's queue = %v, %v; want only their report's request", ids3(got), err)
		}
		all, err := reqs.ListPendingInTenant(ctx, tn.ID(), newestFirst, 10, pagination.Cursor{})
		if err != nil || len(all.Items) < 2 {
			t.Fatalf("whole queue = %v, %v; want every pending request", ids3(all), err)
		}
		none, err := reqs.ListPendingInTenant(ctx, tn.ID(), reportsOf(mine), 10, pagination.Cursor{})
		if err != nil || len(none.Items) != 0 {
			t.Fatalf("a member without reports has a queue of %v, %v; want empty", ids3(none), err)
		}
	})
	// Race (hierarchy round 6, I2): two writers of one request serialise on its row.
	// The cancel is held between its read and its write while an approval tries to
	// commit in that gap. Without the row lock the approval commits and the cancel
	// then overwrites it from its stale snapshot (cancelled, approver wiped, while
	// the approval answered success). With the lock the approval waits for the
	// cancel and finds it no longer pending. Either way what each caller was told
	// must be what is stored.
	t.Run("UpdateByID_WritersSerialiseOnTheRow", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)
		reqs := adapters.NewPermissionRequestRepository(pool, tx)
		tn := seedTenant(t, tenants)
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		member := func(email string) memberid.ID {
			pe := seedPerson(t, persons, email)
			m, err := membership.New(memberid.ID(ids.NewV7().String()), pe.ID(), tn.ID(), "", testNow)
			if err != nil {
				t.Fatalf("membership.New: %v", err)
			}
			if err := memberships.Add(ctx, m); err != nil {
				t.Fatalf("Add membership: %v", err)
			}
			return m.ID()
		}
		requester, approver := member("race-requester-"+ids.NewV7().String()+"@example.test"), member("race-approver-"+ids.NewV7().String()+"@example.test")
		r, err := permissionrequest.New(permissionrequest.ID(ids.NewV7().String()), tn.ID(), requester, permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Read), 7, "needed for the quarterly close", testNow)
		if err != nil {
			t.Fatalf("permissionrequest.New: %v", err)
		}
		if err := reqs.Add(ctx, r); err != nil {
			t.Fatalf("Add request: %v", err)
		}

		loaded, approvalDone := make(chan struct{}), make(chan struct{})
		cancelErr := make(chan error, 1)
		go func() {
			cancelErr <- reqs.UpdateByID(ctx, tn.ID(), r.ID(), func(loadedReq *permissionrequest.Request) (bool, error) {
				close(loaded) // the cancel has read the request as pending
				select {
				case <-approvalDone: // the approval committed in the gap (no row lock)
				case <-time.After(2 * time.Second): // the approval is waiting for this transaction (row lock)
				}
				return true, loadedReq.Cancel(testNow.Add(time.Minute))
			})
		}()
		<-loaded
		approveErr := reqs.UpdateByID(ctx, tn.ID(), r.ID(), func(loadedReq *permissionrequest.Request) (bool, error) {
			return true, loadedReq.Approve(approver, "go ahead", ids.NewV7(), testNow.Add(24*time.Hour), testNow.Add(time.Minute))
		})
		close(approvalDone)
		cancelResult := <-cancelErr

		got, err := reqs.GetByID(ctx, tn.ID(), r.ID())
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		switch got.State() {
		case permissionrequest.StateApproved:
			if cancelResult == nil || approveErr != nil || got.ApproverMembershipID() != approver {
				t.Fatalf("stored approved (approver %q) but approve answered %v and cancel answered %v", got.ApproverMembershipID(), approveErr, cancelResult)
			}
		case permissionrequest.StateCancelled:
			if cancelResult != nil || approveErr == nil {
				t.Fatalf("stored cancelled but cancel answered %v and approve answered %v: an approval that said success was erased", cancelResult, approveErr)
			}
			if got.ApproverMembershipID() != "" {
				t.Fatalf("cancelled request still carries approver %q", got.ApproverMembershipID())
			}
		default:
			t.Fatalf("request ended %s", got.State())
		}
	})
	// SQL-contract: the queue filters by requester and by the time asked (from inclusive, before exclusive), and
	// reads oldest first unless asked otherwise, resuming from its cursor.
	t.Run("ListPendingInTenant_RequesterDateAndOrder", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)
		reqs := adapters.NewPermissionRequestRepository(pool, tx)
		tn := seedTenant(t, tenants)
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		member := func(email string) memberid.ID {
			pe := seedPerson(t, persons, email)
			m, err := membership.New(memberid.ID(ids.NewV7().String()), pe.ID(), tn.ID(), "", testNow)
			if err != nil {
				t.Fatalf("membership.New: %v", err)
			}
			if err := memberships.Add(ctx, m); err != nil {
				t.Fatalf("Add membership: %v", err)
			}
			return m.ID()
		}
		one, two := member(faketest.New(t).Email("rd-one")), member(faketest.New(t).Email("rd-two"))
		p := permission.IdentityPermissions
		file := func(who memberid.ID, perm string, at time.Time) string {
			r, err := permissionrequest.New(permissionrequest.ID(ids.NewV7().String()), tn.ID(), who, permission.FromConstant(perm), 7, "needed for the quarterly close", at)
			if err != nil {
				t.Fatalf("permissionrequest.New: %v", err)
			}
			if err := reqs.Add(ctx, r); err != nil {
				t.Fatalf("Add request: %v", err)
			}
			return r.ID().String()
		}
		first := file(one, p.Crm.Leads.Read, testNow)
		second := file(two, p.Crm.Leads.Read, testNow.Add(time.Hour))
		third := file(one, p.Crm.Leads.Assign, testNow.Add(2*time.Hour))

		at := func(d time.Duration) *time.Time { v := testNow.Add(d); return &v }
		for name, c := range map[string]struct {
			filter permissionrequest.QueueFilter
			want   []string
		}{
			"oldest first":    {permissionrequest.QueueFilter{}, []string{first, second, third}},
			"newest first":    {newestFirst, []string{third, second, first}},
			"one requester":   {permissionrequest.QueueFilter{Requesters: []memberid.ID{one}}, []string{first, third}},
			"a date range":    {permissionrequest.QueueFilter{CreatedFrom: at(time.Hour), CreatedBefore: at(2 * time.Hour)}, []string{second}},
			"requester dated": {permissionrequest.QueueFilter{Requesters: []memberid.ID{two}, CreatedFrom: at(2 * time.Hour)}, []string{}},
		} {
			var got []string
			cursor := pagination.Cursor{}
			for range 5 {
				page, err := reqs.ListPendingInTenant(ctx, tn.ID(), c.filter, 1, cursor)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				got = append(got, ids3(page)...)
				if !page.HasMore {
					break
				}
				cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListIdentityPermissionRequests, tn.ID()), c.filter.Sort(), pagination.ValueTime)
				if err != nil {
					t.Fatalf("%s: decode: %v", name, err)
				}
			}
			if !slices.Equal(got, c.want) && (len(got) > 0 || len(c.want) > 0) {
				t.Errorf("%s = %v, want %v", name, got, c.want)
			}
		}
	})
}

func ids3(p pagination.Page[*permissionrequest.Request]) []string {
	out := make([]string, 0, len(p.Items))
	for _, r := range p.Items {
		out = append(out, r.ID().String())
	}
	return out
}

// newestFirst is the unfiltered queue newest first.
var newestFirst = permissionrequest.QueueFilter{NewestFirst: true}

func reportsOf(m memberid.ID) permissionrequest.QueueFilter {
	return permissionrequest.QueueFilter{ReportsTo: m, NewestFirst: true}
}

func decodeQueueCursor(t *testing.T, tid tenancy.ID, raw string) pagination.Cursor {
	t.Helper()
	c, err := pagination.DecodeFor(raw, pagination.BindTenant(pagination.ListIdentityPermissionRequests, tid), "created:desc", pagination.ValueTime)
	if err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	return c
}

func decodeCursor(t *testing.T, bind pagination.Binding, raw string) pagination.Cursor {
	t.Helper()
	c, err := pagination.Decode(raw, bind)
	if err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	return c
}
