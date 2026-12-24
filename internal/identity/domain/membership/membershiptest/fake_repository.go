// Package membershiptest provides the in-memory FakeRepository
// implementing [membership.Repository]. Used by app-layer handler tests
// + downstream integration scenarios that need a working Membership
// store without a Postgres dependency.
//
// TDL CANON (ThreeDotsLabs Wild Workouts + "Go with the Domain"):
//
//   - The fake lives in a sibling package <aggregate>test/, co-located
//     with the domain aggregate it implements an interface from. Same
//     visibility surface as the aggregate itself; no special test-side
//     plumbing.
//   - The fake is a FAITHFUL implementation of [membership.Repository]
//     — not a mock-with-canned-responses. It honors every contract
//     guarantee: ErrNotFound on missing IDs, ErrAlreadyMember on a
//     second membership of one Person in one tenant (mirrors the SQL
//     unique index uq_memberships_person_tenant), joined_at
//     ordering on ListForTenant, status='active' + tuple-comparison
//     keyset on ListForTenantPage, active-only filter on
//     ExistsActiveSuperAdmin (the fake answers conservatively false since
//     it has no role-flag knowledge — see method doc).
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
package membershiptest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// FakeRepository is the in-memory implementation of
// [membership.Repository]. Zero-value-NOT-usable — construct via
// [NewFakeRepository] so the internal map is initialised. Single-test-
// owner: do NOT share one instance across tests; each test creates its
// own.
type FakeRepository struct {
	// rows is the Membership index by ID. Memberships are not
	// row-level soft-deleted; the aggregate carries a Status enum
	// (Active / Inactive). Lookups by ID succeed for every row
	// regardless of status — the contract method that filters is
	// the `_active_only` variants (ListForTenantPage, ListActiveForPerson,
	// ExistsActiveSuperAdmin).
	rows map[memberid.ID]*membership.Membership

	// emails is the person → email the SQL adapter joins for ListByEmails; a test records it
	// with [FakeRepository.RecordEmail] (the fake holds no persons).
	emails map[person.ID]email.Address
}

// NewFakeRepository returns an empty in-memory membership repository.
// Single-test-owner — each test should construct its own instance;
// do NOT share one fake across parallel tests (no internal sync).
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{rows: make(map[memberid.ID]*membership.Membership), emails: make(map[person.ID]email.Address)}
}

// RecordEmail tells the fake the email of a person, the join ListByEmails reads in SQL.
func (f *FakeRepository) RecordEmail(id person.ID, e email.Address) { f.emails[id] = e }

// Compile-time interface conformance gate. Drift in
// [membership.Repository] (a method renamed, signature changed) breaks
// at build time before any test runs.
var _ membership.Repository = (*FakeRepository)(nil)

// Add persists a brand-new Membership. A second membership of one person
// in one tenant, in any status, is [membership.ErrAlreadyMember]
// (uq_memberships_person_tenant). A person may be Active in several
// tenants (ADR 0079).
func (f *FakeRepository) Add(_ context.Context, m *membership.Membership) error {
	if f.mobileTaken(m, nil) {
		return membership.ErrMobileTaken
	}
	for _, existing := range f.rows {
		if existing.PersonID() == m.PersonID() && existing.TenantID() == m.TenantID() {
			return membership.ErrAlreadyMember
		}
	}
	f.rows[m.ID()] = m
	return nil
}

// AddMany persists brand-new memberships of one tenant all or nothing: a person who already has
// a membership in the tenant (or twice in the batch) is [membership.ErrAlreadyMember] and nothing
// is stored (uq_memberships_person_tenant).
func (f *FakeRepository) AddMany(_ context.Context, tenantID tenancy.ID, ms []*membership.Membership) error {
	seen := make(map[person.ID]struct{}, len(ms))
	for _, m := range ms {
		if m.TenantID() != tenantID {
			return fmt.Errorf("membershiptest: AddMany of tenant %s got a membership of %s", tenantID, m.TenantID())
		}
		if !m.OnlyRegisteredPending() || m.Designation() != "" || m.Department() != "" || m.StatusMessage() != "" ||
			len(m.GrantedPermissions()) > 0 || len(m.RevokedPermissions()) > 0 {
			return fmt.Errorf("membershiptest: AddMany got membership %s with what the adapter would lose", m.ID())
		}
		if _, dup := seen[m.PersonID()]; dup {
			return membership.ErrAlreadyMember
		}
		seen[m.PersonID()] = struct{}{}
		for _, existing := range f.rows {
			if existing.PersonID() == m.PersonID() && existing.TenantID() == tenantID {
				return membership.ErrAlreadyMember
			}
		}
	}
	for i, m := range ms {
		if f.mobileTaken(m, ms[:i]) {
			return membership.ErrMobileTaken
		}
	}
	for _, m := range ms {
		f.rows[m.ID()] = m
	}
	return nil
}

// ListByEmails returns the tenant's memberships (any status) whose person has one of the emails
// ([FakeRepository.RecordEmail]).
func (f *FakeRepository) ListByEmails(_ context.Context, tenantID tenancy.ID, es []email.Address) ([]membership.MemberByEmail, error) {
	var out []membership.MemberByEmail
	for _, m := range f.rows {
		if m.TenantID() != tenantID {
			continue
		}
		if e, ok := f.emails[m.PersonID()]; ok && slices.Contains(es, e) {
			out = append(out, membership.MemberByEmail{Email: e, Membership: m})
		}
	}
	return out, nil
}

// ListCurrentRefsForPersons returns each person's current (Active or Inactive) memberships,
// ordered by tenant; a person current nowhere is absent.
func (f *FakeRepository) ListCurrentRefsForPersons(_ context.Context, personIDs []person.ID) (map[person.ID][]membership.Ref, error) {
	out := map[person.ID][]membership.Ref{}
	for _, m := range f.rows {
		if m.Status().IsCurrent() && slices.Contains(personIDs, m.PersonID()) {
			out[m.PersonID()] = append(out[m.PersonID()], membership.RefOf(m))
		}
	}
	for _, refs := range out {
		slices.SortFunc(refs, func(a, b membership.Ref) int { return cmp.Compare(a.TenantID.String(), b.TenantID.String()) })
	}
	return out, nil
}

// UpdateByID loads, mutates via updateFn, persists — faithfully
// mirroring the pg adapter's load→updateFn→(persist?) contract.
// Returns [membership.ErrNotFound] if the Membership doesn't exist.
//
// The pg adapter loads inside the tx, runs updateFn, and on
// `(false, nil)` returns WITHOUT writing any row or draining events —
// the mutations never reach storage. To honor that LSP contract the
// fake snapshots the stored aggregate BEFORE calling updateFn and, on
// `(false, nil)` (or error), ROLLS the stored row back to that snapshot
// — so mutations made under a no-persist decision are discarded.
// Pointer identity is preserved so a commit==true caller still observes
// the mutation it made through its own reference (the in-place idiom the
// handler tests rely on).
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenancy.ID, id memberid.ID, updateFn func(*membership.Membership) (bool, error)) error {

	stored, ok := f.rows[id]
	if !ok {
		return membership.ErrNotFound
	}
	if stored.TenantID() != tenantID {
		return membership.ErrNotFound
	}
	snapshot := cloneMembership(stored)
	commit, err := updateFn(stored)
	if err != nil {
		return err
	}
	if !commit {
		*stored = *snapshot // roll back mutations — mirror the adapter's no-persist branch
		return nil
	}
	if f.mobileTaken(stored, nil) {
		*stored = *snapshot // uq_memberships_tenant_mobile refused the write
		return membership.ErrMobileTaken
	}
	return nil
}

// cloneMembership produces an independent copy of a Membership via a
// Snapshot round-trip (the same rehydration path the pg adapter uses on
// load), so mutations on the working copy can't leak into the stored
// original until the updateFn elects to commit. Pending events are
// intentionally not carried — the adapter loads an event-free aggregate
// too.
func cloneMembership(m *membership.Membership) *membership.Membership {
	return membership.UnmarshalFromDB(membership.Snapshot{
		ID:                 m.ID(),
		PersonID:           m.PersonID(),
		TenantID:           m.TenantID(),
		Status:             m.Status(),
		JoinedAt:           m.JoinedAt(),
		LeftAt:             m.LeftAt(),
		RoleAssignments:    m.RoleAssignments(),
		GrantedPermissions: m.GrantedPermissions(),
		RevokedPermissions: m.RevokedPermissions(),
		Designation:        m.Designation(),
		Department:         m.Department(),
		StatusMessage:      m.StatusMessage(),
		ReportsTo:          m.ReportsTo(),
		CreatedBy:          m.CreatedBy(),
		ImportID:           m.ImportID(),
		Mobile:             m.Mobile(),
		MobileSetByAdmin:   m.MobileSetByAdmin(),
	})
}

// GetByID returns the Membership or [membership.ErrNotFound]. Returns
// any status (Active or Inactive); active-only filtering is the
// caller's responsibility (mirrors the SQL adapter's RLS-scoped read
// which returns rows of any status).
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id memberid.ID) (*membership.Membership, error) {

	m, ok := f.rows[id]
	if !ok {
		return nil, membership.ErrNotFound
	}
	if m.TenantID() != tenantID {
		return nil, membership.ErrNotFound
	}
	return m, nil
}

// GetActiveForPersonInTenant returns the Person's Active Membership in
// tenantID or [membership.ErrNotFound].
func (f *FakeRepository) GetActiveForPersonInTenant(_ context.Context, tenantID tenancy.ID, personID person.ID) (*membership.Membership, error) {
	for _, m := range f.rows {
		if m.PersonID() == personID && m.TenantID() == tenantID && m.Status() == membership.StatusActive {
			return m, nil
		}
	}
	return nil, membership.ErrNotFound
}

// ListActiveForPerson returns every Active Membership of the Person across
// tenants, ordered by tenant id like the SQL adapter.
func (f *FakeRepository) ListActiveForPerson(_ context.Context, personID person.ID) ([]*membership.Membership, error) {
	var out []*membership.Membership
	for _, m := range f.rows {
		if m.PersonID() == personID && m.Status() == membership.StatusActive {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *membership.Membership) int { return cmp.Compare(a.TenantID(), b.TenantID()) })
	return out, nil
}

// ListForTenant returns all Memberships under the supplied tenant
// (every status) ordered by joined_at — same ORDER BY clause as the
// SQL adapter's ListMembershipsInCurrentTenant.
func (f *FakeRepository) ListForTenant(_ context.Context, tenantID tenancy.ID) ([]*membership.Membership, error) {

	var out []*membership.Membership
	for _, m := range f.rows {
		if m.TenantID() == tenantID {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *membership.Membership) int {
		return a.JoinedAt().Compare(b.JoinedAt())
	})
	return out, nil
}

// GetByIDs returns the memberships of the tenant with the given ids (any
// status); ids with no row are absent. Order: joined_at, like the SQL.
func (f *FakeRepository) GetByIDs(_ context.Context, tenantID tenancy.ID, ids []memberid.ID) ([]*membership.Membership, error) {
	var out []*membership.Membership
	for _, id := range ids {
		if m, ok := f.rows[id]; ok && m.TenantID() == tenantID {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *membership.Membership) int {
		return a.JoinedAt().Compare(b.JoinedAt())
	})
	return out, nil
}

// ListHoldingRole returns every Membership of the tenant (any status) holding
// roleID, joined_at then id ascending (the adapter's order).
func (f *FakeRepository) ListHoldingRole(_ context.Context, tenantID tenancy.ID, roleID role.ID) ([]*membership.Membership, error) {
	var out []*membership.Membership
	for _, m := range f.rows {
		if m.TenantID() == tenantID && slices.Contains(m.RoleAssignments(), roleID) {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *membership.Membership) int {
		return cmp.Or(a.JoinedAt().Compare(b.JoinedAt()), cmp.Compare(a.ID().String(), b.ID().String()))
	})
	return out, nil
}

// ListReportingLinks returns the managers and direct reports of ids that are not
// in ids, any status, joined_at then id ascending (the adapter order).
func (f *FakeRepository) ListReportingLinks(_ context.Context, tenantID tenancy.ID, ids []memberid.ID) ([]*membership.Membership, error) {
	managers := make(map[memberid.ID]struct{})
	for _, id := range ids {
		if m, ok := f.rows[id]; ok && m.TenantID() == tenantID && !m.ReportsTo().IsZero() {
			managers[m.ReportsTo()] = struct{}{}
		}
	}
	var out []*membership.Membership
	for _, m := range f.rows {
		if m.TenantID() != tenantID || slices.Contains(ids, m.ID()) {
			continue
		}
		_, isManager := managers[m.ID()]
		if isManager || (!m.ReportsTo().IsZero() && slices.Contains(ids, m.ReportsTo())) {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *membership.Membership) int {
		return cmp.Or(a.JoinedAt().Compare(b.JoinedAt()), cmp.Compare(a.ID().String(), b.ID().String()))
	})
	return out, nil
}

// ListDirectReports returns the memberships of the tenant (any status) that report to
// managerID, joined_at then id ascending (the adapter order).
func (f *FakeRepository) ListDirectReports(_ context.Context, tenantID tenancy.ID, managerID memberid.ID) ([]*membership.Membership, error) {
	var out []*membership.Membership
	for _, m := range f.rows {
		if m.TenantID() == tenantID && m.ReportsTo() == managerID {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *membership.Membership) int {
		return cmp.Or(a.JoinedAt().Compare(b.JoinedAt()), cmp.Compare(a.ID().String(), b.ID().String()))
	})
	return out, nil
}

// GetSubtreeHeight is the number of levels under id, any status, cycle-safe and capped at 64
// levels (hierarchy.MaxReportingDepth), like the adapter.
func (f *FakeRepository) GetSubtreeHeight(_ context.Context, tenantID tenancy.ID, id memberid.ID) (int, error) {
	seen := map[memberid.ID]struct{}{id: {}}
	level := []memberid.ID{id}
	height := 0
	for height < 64 {
		var next []memberid.ID
		for _, m := range f.rows {
			if m.TenantID() != tenantID || !slices.Contains(level, m.ReportsTo()) {
				continue
			}
			if _, dup := seen[m.ID()]; dup {
				continue
			}
			seen[m.ID()] = struct{}{}
			next = append(next, m.ID())
		}
		if len(next) == 0 {
			break
		}
		level = next
		height++
	}
	return height, nil
}

// GetDepths walks each id's chain upward like the adapter: members above it, any status, at most
// 65 (hierarchy.MaxReportingDepth + 1; the domain does not import common/hierarchy); an id the
// tenant does not hold has no entry.
func (f *FakeRepository) GetDepths(_ context.Context, tenantID tenancy.ID, ids []memberid.ID) (map[memberid.ID]int, error) {
	byID := map[memberid.ID]*membership.Membership{}
	for _, m := range f.rows {
		if m.TenantID() == tenantID {
			byID[m.ID()] = m
		}
	}
	out := map[memberid.ID]int{}
	for _, id := range ids {
		m, ok := byID[id]
		if !ok {
			continue
		}
		depth := 0
		for depth <= 64 {
			above, ok := byID[m.ReportsTo()]
			if !ok {
				break
			}
			m, depth = above, depth+1
		}
		out[id] = depth
	}
	return out, nil
}

// ListForTenantPage returns the keyset-paginated slice of ACTIVE
// Memberships per ADR 0038. Mirrors the SQL adapter's
// ListActiveMembershipsInTenantPage:
//   - filter: status = 'active'
//   - cursor predicate: (joined_at, id) < (beforeJoinedAt, beforeID)
//   - order: joined_at DESC, id DESC
//   - limit applied AFTER ordering
//
// Note: the SQL adapter takes a beforeID as uuid; the fake compares as
// string. limit must be positive (mirrors the adapter's validation).
func (f *FakeRepository) ListForTenantPage(_ context.Context, tenantID tenancy.ID, beforeJoinedAt time.Time, beforeID string, limit int) ([]*membership.Membership, error) {

	var out []*membership.Membership
	for _, m := range f.rows {
		if m.TenantID() != tenantID {
			continue
		}
		if m.Status() != membership.StatusActive {
			continue
		}
		// (joined_at, id) < (before_joined_at, before_id) — strict
		// lexicographic tuple comparison.
		if m.JoinedAt().Before(beforeJoinedAt) {
			out = append(out, m)
			continue
		}
		if m.JoinedAt().Equal(beforeJoinedAt) && m.ID().String() < beforeID {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *membership.Membership) int {
		return cmp.Or(
			b.JoinedAt().Compare(a.JoinedAt()),            // joined_at DESC
			cmp.Compare(b.ID().String(), a.ID().String()), // id DESC
		)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListAllForPerson returns every Membership (Active + Inactive) the
// supplied Person holds across all tenants. Empty slice (not
// ErrNotFound) when none exist — matches the SQL adapter's
// ListMembershipsForPerson semantics.
func (f *FakeRepository) ListAllForPerson(_ context.Context, personID person.ID) ([]*membership.Membership, error) {

	var out []*membership.Membership
	for _, m := range f.rows {
		if m.PersonID() == personID {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *membership.Membership) int {
		return a.JoinedAt().Compare(b.JoinedAt())
	})
	return out, nil
}

// ListCurrentRefsForPersonInTx returns the id, tenant and status of the Person's
// CURRENT (Active or Inactive) Memberships across all tenants, ordered by tenant.
// The fake has no transaction to require; the SQL adapter refuses to run outside one.
func (f *FakeRepository) ListCurrentRefsForPersonInTx(_ context.Context, personID person.ID) ([]membership.Ref, error) {
	var out []membership.Ref
	for _, m := range f.rows {
		if m.PersonID() == personID && m.Status().IsCurrent() {
			out = append(out, membership.RefOf(m))
		}
	}
	slices.SortFunc(out, func(a, b membership.Ref) int {
		return cmp.Compare(a.TenantID.String(), b.TenantID.String())
	})
	return out, nil
}

// ExistsActiveSuperAdmin always returns false in the fake — the
// Membership aggregate doesn't expose the role's is_super_admin flag
// (that joins through identity.role_assignments + identity.roles in
// the SQL adapter). Tests that depend on a true return value should
// either:
//
//   - use a dedicated test double (a per-test override map keyed by
//     tenancy.ID — see the `permissions` package's resolver test for
//     prior art), or
//   - run the test as an integration test against testcontainers (the
//     SQL adapter's ListSuperAdminMembershipsInTenant query is the
//     source of truth).
//
// The conservative-false answer mirrors the empty-tenant case in
// production — i.e. a tenant with no SuperAdmin role assignments. It
// does NOT bypass the platform-tenant guard; the suspend
// command consults this method via the SQL adapter at runtime.
func (f *FakeRepository) ExistsActiveSuperAdmin(_ context.Context, _ tenancy.ID) (bool, error) {

	return false, nil
}

// ListForTenantPageByStatus mirrors the SQL adapter for every [membership.StatusFilter].
func (f *FakeRepository) ListForTenantPageByStatus(ctx context.Context, tenantID tenancy.ID, filter membership.StatusFilter, beforeJoinedAt time.Time, beforeID string, limit int) ([]*membership.Membership, error) {
	if filter == membership.FilterActive {
		return f.ListForTenantPage(ctx, tenantID, beforeJoinedAt, beforeID, limit)
	}
	var out []*membership.Membership
	for _, m := range f.rows {
		if m.TenantID() != tenantID {
			continue
		}
		if !statusMatches(filter, m.Status()) {
			continue
		}
		if m.JoinedAt().Before(beforeJoinedAt) || (m.JoinedAt().Equal(beforeJoinedAt) && m.ID().String() < beforeID) {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *membership.Membership) int {
		return cmp.Or(b.JoinedAt().Compare(a.JoinedAt()), cmp.Compare(b.ID().String(), a.ID().String()))
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListForTenantPageFiltered mirrors the SQL adapter: the status listing narrowed by every filter,
// ordered by when added or by joining date. It holds no persons, so a name order is the added order.
func (f *FakeRepository) ListForTenantPageFiltered(_ context.Context, tenantID tenancy.ID, lf membership.ListFilter, afterID string, limit int) ([]*membership.Membership, error) {
	var out []*membership.Membership
	for _, m := range f.rows {
		if m.TenantID() == tenantID && f.matchesFilter(m, lf) {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b *membership.Membership) int {
		byKey := a.JoinedAt().Compare(b.JoinedAt())
		if lf.Sort == membership.SortJoinedOn {
			if a.JoinedOn().IsZero() != b.JoinedOn().IsZero() {
				if a.JoinedOn().IsZero() {
					return 1
				}
				return -1
			}
			byKey = a.JoinedOn().Compare(b.JoinedOn())
		}
		c := cmp.Or(byKey, cmp.Compare(a.ID().String(), b.ID().String()))
		if lf.Ascending {
			return c
		}
		return -c
	})
	if afterID != "" {
		i := slices.IndexFunc(out, func(m *membership.Membership) bool { return m.ID().String() == afterID })
		if i < 0 {
			return nil, nil
		}
		out = out[i+1:]
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// statusMatches is the status predicate of every listing; the zero filter is the active one.
func statusMatches(filter membership.StatusFilter, s membership.Status) bool {
	switch filter {
	case membership.FilterAll:
		return true
	case membership.FilterInactive:
		return s == membership.StatusInactive
	case membership.FilterLeft:
		return s == membership.StatusLeft
	default:
		return s == membership.StatusActive
	}
}

// matchesFilter is the status and narrowing predicate of [FakeRepository.ListForTenantPageFiltered].
func (f *FakeRepository) matchesFilter(m *membership.Membership, lf membership.ListFilter) bool {
	if !statusMatches(lf.Status, m.Status()) {
		return false
	}
	if !lf.ReportsTo.IsZero() && m.ReportsTo() != lf.ReportsTo {
		return false
	}
	switch lf.Manager {
	case membership.ManagerNone:
		if !m.ReportsTo().IsZero() {
			return false
		}
	case membership.ManagerLeft:
		mgr, ok := f.rows[m.ReportsTo()]
		if !ok || mgr.TenantID() != m.TenantID() || mgr.Status() != membership.StatusLeft {
			return false
		}
	}
	if lf.ImportID != "" && m.ImportID() != lf.ImportID {
		return false
	}
	if lf.Department != "" && !strings.EqualFold(m.Department(), lf.Department) {
		return false
	}
	if lf.EmploymentType != "" && m.EmploymentType() != lf.EmploymentType {
		return false
	}
	return lf.RoleID == "" || slices.Contains(m.RoleAssignments(), lf.RoleID)
}

// CountByStatus counts the tenant's memberships per status.
func (f *FakeRepository) CountByStatus(_ context.Context, tenantID tenancy.ID) (membership.StatusCounts, error) {
	var out membership.StatusCounts
	for _, m := range f.rows {
		if m.TenantID() != tenantID {
			continue
		}
		switch m.Status() {
		case membership.StatusActive:
			out.Active++
		case membership.StatusInactive:
			out.Inactive++
		case membership.StatusLeft:
			out.Left++
		}
	}
	return out, nil
}

// mobileTaken mirrors uq_memberships_tenant_mobile: m holds a mobile and has not left, and another
// stored member of its tenant who has not left (or one of also, the batch before it) holds the same.
func (f *FakeRepository) mobileTaken(m *membership.Membership, also []*membership.Membership) bool {
	if m.Mobile() == "" || m.Status() == membership.StatusLeft {
		return false
	}
	holds := func(o *membership.Membership) bool {
		return o.ID() != m.ID() && o.TenantID() == m.TenantID() && o.Mobile() == m.Mobile() && o.Status() != membership.StatusLeft
	}
	for _, o := range f.rows {
		if holds(o) {
			return true
		}
	}
	return slices.ContainsFunc(also, holds)
}

// ListCurrentByMobiles answers, per mobile asked, the member of the tenant who has not left and holds it.
func (f *FakeRepository) ListCurrentByMobiles(_ context.Context, tenantID tenancy.ID, mobiles []string) (map[string]membership.MobileHolder, error) {
	out := map[string]membership.MobileHolder{}
	for _, m := range f.rows {
		if m.TenantID() == tenantID && m.Mobile() != "" && m.Status() != membership.StatusLeft && slices.Contains(mobiles, m.Mobile()) {
			out[m.Mobile()] = membership.MobileHolder{ID: m.ID(), SetByAdmin: m.MobileSetByAdmin()}
		}
	}
	return out, nil
}
