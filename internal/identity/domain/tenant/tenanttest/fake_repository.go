// Package tenanttest provides the in-memory FakeRepository implementing
// [tenant.Repository]. Used by app-layer handler tests + downstream
// integration scenarios that need a working tenant store without a
// Postgres dependency.
//
// TDL CANON (ThreeDotsLabs Wild Workouts + "Go with the Domain"):
//
//   - The fake lives in a sibling package <aggregate>test/, co-located
//     with the domain aggregate it implements an interface from. Same
//     visibility surface as the aggregate itself; no special test-side
//     plumbing.
//   - The fake is a FAITHFUL implementation of [tenant.Repository] — not
//     a mock-with-canned-responses. It honors every contract guarantee:
//     ErrNotFound on missing IDs/slugs, ErrSlugTaken on duplicate slug
//     at Add time (mirrors the SQL unique-constraint translation),
//     created_at ordering on the pages.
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
package tenanttest

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository is the in-memory implementation of [tenant.Repository].
// Zero-value-NOT-usable — construct via [NewFakeRepository] so the
// internal maps are initialised. Single-test-owner: do NOT share one
// instance across tests; each test creates its own.
type FakeRepository struct {
	// rows is the tenant index by ID. A tenant is never deleted (ADR 0071).
	rows map[tenancy.ID]*tenant.Tenant

	// slugs is the slug → tenancy.ID index for ErrSlugTaken enforcement.
	// Mirrors the SQL unique constraint on tenants.slug — there is no
	// partial-index here because tenants.slug is a global unique key
	// regardless of status.
	slugs map[string]tenancy.ID
}

// NewFakeRepository returns an empty in-memory tenant repository.
// Single-test-owner — each test should construct its own instance;
// do NOT share one fake across parallel tests (no internal sync).
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{
		rows:  make(map[tenancy.ID]*tenant.Tenant),
		slugs: make(map[string]tenancy.ID),
	}
}

// Compile-time interface conformance gate. Drift in [tenant.Repository]
// (a method renamed, signature changed) breaks at build time before
// any test runs.
var _ tenant.Repository = (*FakeRepository)(nil)

// Add persists a brand-new tenant. Returns [tenant.ErrSlugTaken] if a
// tenant with the same slug already exists. Mirrors the SQL adapter's
// unique-constraint translation.
func (f *FakeRepository) Add(_ context.Context, t *tenant.Tenant) error {

	if _, taken := f.slugs[t.Slug().String()]; taken {
		return tenant.ErrSlugTaken
	}
	f.rows[t.ID()] = t
	f.slugs[t.Slug().String()] = t.ID()
	return nil
}

// UpdateByID loads, mutates via updateFn, then either persists
// (commit=true) or rolls back (commit=false / err). Returns
// [tenant.ErrNotFound] if the tenant doesn't exist.
//
// The fake doesn't deep-copy the tenant before passing to updateFn; the
// caller observes mutations even if it returns (false, nil). This
// mirrors the pg adapter's behavior — both rely on the aggregate's
// invariants being re-checked at persist time, not snapshot-rollback.
func (f *FakeRepository) UpdateByID(_ context.Context, id tenancy.ID, updateFn func(*tenant.Tenant) (bool, error)) error {

	t, ok := f.rows[id]
	if !ok {
		return tenant.ErrNotFound
	}
	commit, err := updateFn(t)
	if err != nil {
		return err
	}
	if !commit {
		return nil
	}
	// Aggregate may have rotated slug as part of the mutation; re-key
	// the slugs index from scratch for this tenant.
	for k, kID := range f.slugs {
		if kID == id {
			delete(f.slugs, k)
			break
		}
	}
	f.slugs[t.Slug().String()] = id
	return nil
}

// GetByID returns the tenant or [tenant.ErrNotFound].
func (f *FakeRepository) GetByID(_ context.Context, id tenancy.ID) (*tenant.Tenant, error) {

	t, ok := f.rows[id]
	if !ok {
		return nil, tenant.ErrNotFound
	}
	return t, nil
}

// GetBySlug returns the tenant by URL slug or [tenant.ErrNotFound].
func (f *FakeRepository) GetBySlug(_ context.Context, s slug.Slug) (*tenant.Tenant, error) {

	id, ok := f.slugs[s.String()]
	if !ok {
		return nil, tenant.ErrNotFound
	}
	t, ok := f.rows[id]
	if !ok {
		return nil, tenant.ErrNotFound
	}
	return t, nil
}

// ListPage mirrors the SQL adapter: newest first on (created_at, id) after the cursor, the platform
// company left out, narrowed by status and by a case-insensitive "contains" over slug, legal and
// display name.
func (f *FakeRepository) ListPage(_ context.Context, pf tenant.PageFilter, beforeCreatedAt time.Time, beforeID string, limit int) ([]*tenant.Tenant, error) {
	var out []*tenant.Tenant
	for _, t := range f.rows {
		if t.Slug().String() == tenancy.PlatformSlug || (pf.Status != nil && t.Status() != *pf.Status) {
			continue
		}
		names := strings.ToLower(t.Slug().String() + " " + t.LegalName() + " " + t.DisplayName())
		if pf.Query != "" && !strings.Contains(names, strings.ToLower(pf.Query)) {
			continue
		}
		if t.CreatedAt().Before(beforeCreatedAt) || (t.CreatedAt().Equal(beforeCreatedAt) && t.ID().String() < beforeID) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b *tenant.Tenant) int {
		return cmp.Or(b.CreatedAt().Compare(a.CreatedAt()), cmp.Compare(b.ID().String(), a.ID().String()))
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// CountByStatus counts every tenant per status.
func (f *FakeRepository) CountByStatus(_ context.Context) (tenant.StatusCounts, error) {
	var out tenant.StatusCounts
	for _, t := range f.rows {
		switch t.Status() {
		case tenant.StatusActive:
			out.Active++
		case tenant.StatusSuspended:
			out.Suspended++
		case tenant.StatusPending:
			out.Pending++
		}
	}
	return out, nil
}

// All returns every stored tenant ordered by created_at (test inspection; the repository contract
// has no unpaged list, RG2-M7).
func (f *FakeRepository) All() []*tenant.Tenant {
	out := make([]*tenant.Tenant, 0, len(f.rows))
	for _, t := range f.rows {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b *tenant.Tenant) int {
		return a.CreatedAt().Compare(b.CreatedAt())
	})
	return out
}
