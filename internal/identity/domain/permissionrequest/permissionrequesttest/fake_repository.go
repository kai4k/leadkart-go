// Package permissionrequesttest provides the in-memory FakeRepository
// implementing [permissionrequest.Repository]. Used by app-layer
// handler tests + downstream integration scenarios that need a working
// elevation-request store without a Postgres dependency.
//
// TDL CANON (ThreeDotsLabs Wild Workouts + "Go with the Domain"):
//
//   - The fake lives in a sibling package <aggregate>test/, co-located
//     with the domain aggregate it implements an interface from. Same
//     visibility surface as the aggregate itself; no special test-side
//     plumbing.
//   - The fake is a FAITHFUL implementation of
//     [permissionrequest.Repository] — not a mock-with-canned-responses.
//     It honors every contract guarantee: ErrNotFound on missing IDs,
//     ErrPendingRequestExists on a second Pending row for the same
//     (requester, permission) tuple (mirrors the partial unique index
//     uq_permission_requests_pending), state-transition awareness on
//     UpdateByID (Pending → terminal frees the slot), drain-events on
//     commit.
//   - Single-test-owner pattern: each test creates its OWN
//     FakeRepository via [NewFakeRepository] — no shared mutable state
//     across tests. t.Parallel is naturally safe because no two tests
//     share the same fake instance. This is TDL canon: fakes don't
//     need sync primitives because they're per-test, and putting sync
//     in domain-co-located test packages would trip
//     TestArch_NoGoroutinesInDomain (domain layer is concurrency-free
//     by design — Bryan Mills "Rethinking Concurrency Patterns").
//
// Why fakes, not mocks: per TDL "Go with the Domain" ch. 8, mocks
// couple the test to the call-pattern of the SUT (Subject Under Test);
// fakes couple to the CONTRACT. Refactoring the SUT to use the
// interface differently breaks mock-tests but leaves fake-tests
// green. The contract is the load-bearing thing.
package permissionrequesttest

import (
	"cmp"
	"context"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository is the in-memory implementation of
// [permissionrequest.Repository]. Zero-value-NOT-usable — construct
// via [NewFakeRepository] so the internal maps are initialised.
// Single-test-owner: do NOT share one instance across tests; each test
// creates its own.
type FakeRepository struct {
	// requests is the full Request index by ID, covering every State
	// (Pending / Approved / Denied / Cancelled). Reads do NOT filter
	// by state at the GetByID level — callers inspect r.State().
	requests map[permissionrequest.ID]*permissionrequest.Request

	// pending is the (requester|permission) → permissionrequest.ID
	// index for ErrPendingRequestExists enforcement. Mirrors the
	// partial unique index uq_permission_requests_pending which
	// covers the at-most-one-pending invariant per (requester,
	// permission) tuple. UpdateByID maintains this index as state
	// transitions out of Pending.
	pending map[string]permissionrequest.ID

	// managerOf answers "who does this requester report to" for the
	// reportsTo filter of ListPendingInTenant; nil means nobody does.
	managerOf func(membership.ID) membership.ID
	// rankOf answers "what is this requester's rank" for the rank half of a PendingFilter; nil
	// means every requester holds no live role.
	rankOf func(membership.ID) int
	// lastOldestLimit is the rows of the last ListOldestPending call.
	lastOldestLimit int
	// listPendingCalls counts ListPendingInTenant calls (the queue short-circuit test).
	listPendingCalls int
}

// NewFakeRepository returns an empty in-memory request repository.
// Single-test-owner — each test should construct its own instance;
// do NOT share one fake across parallel tests (no internal sync).
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{
		requests: make(map[permissionrequest.ID]*permissionrequest.Request),
		pending:  make(map[string]permissionrequest.ID),
	}
}

// Compile-time interface conformance gate. Drift in
// [permissionrequest.Repository] (a method renamed, signature changed)
// breaks at build time before any test runs.
var _ permissionrequest.Repository = (*FakeRepository)(nil)

// Add persists a brand-new Pending Request. Returns
// [permissionrequest.ErrPendingRequestExists] if another Pending row
// already exists for the same (requester, permission) tuple — mirrors
// the SQL adapter's translation of SQLSTATE 23505 from the partial
// unique index uq_permission_requests_pending.
//
// Drains domain events from the aggregate so callers can chain
// PullEvents() at the test layer without double-counting.
func (f *FakeRepository) Add(_ context.Context, r *permissionrequest.Request) error {

	if r.State() == permissionrequest.StatePending {
		k := pendingKey(r.RequesterMembershipID(), r.Permission().Name())
		if _, exists := f.pending[k]; exists {
			return permissionrequest.ErrPendingRequestExists
		}
		f.pending[k] = r.ID()
	}
	f.requests[r.ID()] = r
	r.PullEvents()
	return nil
}

// UpdateByID loads (scoped to tenantID), mutates via updateFn,
// persists. Returns [permissionrequest.ErrNotFound] if the row
// doesn't exist OR belongs to a different tenant — mirrors the SQL
// adapter's RLS-bound behavior.
//
// Maintains the pending-tuple index: if the mutation moves State away
// from Pending (→ Approved / Denied / Cancelled), the
// (requester, permission) slot is freed so a future Add can succeed
// for the same tuple. Drains events on commit, matching the SQL
// adapter's drainPermissionRequestEvents → outbox flow.
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenant.ID, id permissionrequest.ID, updateFn func(*permissionrequest.Request) (bool, error)) error {

	x, ok := f.requests[id]
	if !ok {
		return permissionrequest.ErrNotFound
	}
	if x.TenantID() != tenantID {
		return permissionrequest.ErrNotFound
	}
	prevState := x.State()
	prevPerm := x.Permission().Name()
	prevRequester := x.RequesterMembershipID()
	commit, err := updateFn(x)
	if err != nil {
		return err
	}
	if !commit {
		return nil
	}
	// State transitioned out of Pending — free the partial-index slot.
	if prevState == permissionrequest.StatePending && x.State() != permissionrequest.StatePending {
		delete(f.pending, pendingKey(prevRequester, prevPerm))
	}
	x.PullEvents()
	return nil
}

// GetByID returns the Request scoped to tenantID, or
// [permissionrequest.ErrNotFound]. Requests in other tenants are
// hidden — mirrors the SQL adapter's RLS-bound behavior.
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id permissionrequest.ID) (*permissionrequest.Request, error) {

	x, ok := f.requests[id]
	if !ok {
		return nil, permissionrequest.ErrNotFound
	}
	if x.TenantID() != tenantID {
		return nil, permissionrequest.ErrNotFound
	}
	return x, nil
}

// GetPendingForMembership returns every Pending request the supplied
// Membership has open in the supplied tenant. Used by the application
// service to pre-validate the at-most-one-pending invariant before
// mint AND by the requester's UI ("show my pending elevations").
func (f *FakeRepository) GetPendingForMembership(_ context.Context, tenantID tenant.ID, m membership.ID) ([]*permissionrequest.Request, error) {

	var out []*permissionrequest.Request
	for _, x := range f.requests {
		if x.TenantID() != tenantID {
			continue
		}
		if x.RequesterMembershipID() == m && x.State() == permissionrequest.StatePending {
			out = append(out, x)
		}
	}
	return out, nil
}

// ListPendingInTenant returns the keyset-paginated queue of Pending requests
// of the tenant (scoped to tenantID) that filter keeps, in its order. The fake delegates page
// assembly to [pagination.BuildPage] using (CreatedAt, ID) as the sort tuple
// and ignores the cursor like the other list fakes.
//
// filter.ReportsTo, when non-zero, keeps the requests whose requester reports to that
// membership, as the SQL does; the fake has no membership store, so the test
// that uses it installs [FakeRepository.ManagerLookup].
func (f *FakeRepository) ListPendingInTenant(_ context.Context, tenantID tenant.ID, filter permissionrequest.QueueFilter, pageSize int, _ pagination.Cursor) (pagination.Page[*permissionrequest.Request], error) {
	f.listPendingCalls++
	var items []*permissionrequest.Request
	for _, x := range f.requests {
		if x.TenantID() != tenantID || x.State() != permissionrequest.StatePending {
			continue
		}
		if !f.queueKeeps(filter, x) {
			continue
		}
		items = append(items, x)
	}
	slices.SortFunc(items, func(a, b *permissionrequest.Request) int {
		c := cmp.Or(a.CreatedAt().Compare(b.CreatedAt()), cmp.Compare(a.ID().String(), b.ID().String()))
		if filter.NewestFirst {
			return -c
		}
		return c
	})
	return pagination.BuildPage(items, pageSize, pagination.BindTenant(pagination.ListIdentityPermissionRequests, tenantID), func(req *permissionrequest.Request) pagination.Cursor {
		return pagination.Cursor{Key: filter.Sort(), SortValue: req.CreatedAt(), ID: req.ID().String()}
	})
}

func (f *FakeRepository) queueKeeps(filter permissionrequest.QueueFilter, x *permissionrequest.Request) bool {
	rid, at := x.RequesterMembershipID(), x.CreatedAt()
	return (filter.ReportsTo.IsZero() || (f.managerOf != nil && f.managerOf(rid) == filter.ReportsTo)) &&
		(len(filter.Requesters) == 0 || slices.Contains(filter.Requesters, rid)) &&
		(filter.CreatedFrom == nil || !at.Before(*filter.CreatedFrom)) &&
		(filter.CreatedBefore == nil || at.Before(*filter.CreatedBefore))
}

// ListOldestPending keeps the tenant's Pending requests that filter keeps (the reportsTo half as
// [FakeRepository.ListPendingInTenant], the rank half through [FakeRepository.RankLookup]), counts
// them up to window and returns the rows oldest of them: one set, as the SQL reads it.
func (f *FakeRepository) ListOldestPending(_ context.Context, tenantID tenant.ID, filter permissionrequest.PendingFilter, rows, window int) (permissionrequest.OldestPending, error) {
	f.listPendingCalls++
	f.lastOldestLimit = rows
	var items []*permissionrequest.Request
	for _, x := range f.requests {
		rid := x.RequesterMembershipID()
		if x.TenantID() != tenantID || x.State() != permissionrequest.StatePending || (!filter.Excluding.IsZero() && rid == filter.Excluding) {
			continue
		}
		if !filter.ReportsTo.IsZero() && (f.managerOf == nil || f.managerOf(rid) != filter.ReportsTo) {
			continue
		}
		if filter.RankBound && f.rank(rid) <= filter.RankFloor {
			continue
		}
		items = append(items, x)
	}
	slices.SortFunc(items, func(a, b *permissionrequest.Request) int {
		return cmp.Or(a.CreatedAt().Compare(b.CreatedAt()), cmp.Compare(a.ID().String(), b.ID().String()))
	})
	items = items[:min(window, len(items))]
	return permissionrequest.OldestPending{Waiting: len(items), Requests: items[:min(max(rows, 0), len(items))]}, nil
}

func (f *FakeRepository) rank(id membership.ID) int {
	if f.rankOf == nil {
		return role.HierarchyLevelNoRole
	}
	return f.rankOf(id)
}

// LastOldestLimit is the rows of the last ListOldestPending call.
func (f *FakeRepository) LastOldestLimit() int { return f.lastOldestLimit }

// ListByRequester returns the keyset-paginated history of every state
// for the supplied Requester Membership (scoped to tenantID). Used by
// the requester's "my requests" UI.
func (f *FakeRepository) ListByRequester(_ context.Context, tenantID tenant.ID, requester membership.ID, pageSize int, _ pagination.Cursor) (pagination.Page[*permissionrequest.Request], error) {

	var items []*permissionrequest.Request
	for _, x := range f.requests {
		if x.TenantID() != tenantID {
			continue
		}
		if x.RequesterMembershipID() == requester {
			items = append(items, x)
		}
	}
	return pagination.BuildPage(items, pageSize, pagination.BindTenant(pagination.ListIdentityMyPermissionRequests, tenantID), func(req *permissionrequest.Request) pagination.Cursor {
		return pagination.Cursor{SortValue: req.CreatedAt(), ID: req.ID().String()}
	})
}

// pendingKey is the (membership, permission name) composite used for
// ErrPendingRequestExists enforcement. Mirrors the partial unique
// index keyspace.
func pendingKey(m membership.ID, perm string) string {
	return m.String() + "|" + perm
}

// ManagerLookup installs the requester -> manager lookup the reportsTo filter of
// ListPendingInTenant uses (the fake keeps no memberships).
func (f *FakeRepository) ManagerLookup(fn func(membership.ID) membership.ID) { f.managerOf = fn }

// RankLookup installs the requester -> rank lookup the rank half of a [permissionrequest.PendingFilter]
// uses (the fake keeps no roles). Without one every requester has the rank of a member with no
// live role, as the SQL reads a member with no role assignment.
func (f *FakeRepository) RankLookup(fn func(membership.ID) int) { f.rankOf = fn }

// ListPendingCalls is how many times ListPendingInTenant was called.
func (f *FakeRepository) ListPendingCalls() int { return f.listPendingCalls }
