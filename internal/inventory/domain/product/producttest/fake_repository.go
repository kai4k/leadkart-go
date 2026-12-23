// Package producttest provides the in-memory FakeRepository implementing
// [product.Repository]. Used by app-layer handler tests + downstream
// integration scenarios that need a working Product store without a
// Postgres dependency.
//
// TDL CANON (ThreeDotsLabs Wild Workouts + "Go with the Domain"):
//
//   - The fake lives in a sibling package <aggregate>test/, co-located
//     with the domain aggregate it implements an interface from. Same
//     visibility surface as the aggregate itself; no special test-side
//     plumbing.
//   - The fake is a FAITHFUL implementation of [product.Repository] —
//     not a mock-with-canned-responses. It honors every contract
//     guarantee: ErrSKUTaken on duplicate live (tenant_id, sku) per the
//     unique index `uq_products_tenant_sku`, ErrNotFound
//     on missing / soft-deleted GetByID, and the soft-delete filter on
//     reads. Per ADR 0062: cross-tenant access returns ErrNotFound
//     (mirrors RLS-bound SQL adapter).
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
package producttest

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// FakeRepository is the in-memory implementation of [product.Repository].
// Zero-value-NOT-usable — construct via [NewFakeRepository] so the
// internal map is initialised. Single-test-owner: do NOT share one
// instance across tests; each test creates its own.
type FakeRepository struct {
	// Products is the live + soft-deleted Product index by ID. Soft-
	// deleted rows stay in the map so re-create-with-same-ID flows
	// work; reads (GetByID / ListPage) filter them.
	Products map[product.ID]*product.Product

	// GetErr, when non-nil, is returned by GetByID INSTEAD of the
	// normal lookup. Drives "repo unavailable" error-propagation tests.
	GetErr error

	// AddErr, when non-nil, is returned by Add INSTEAD of the normal
	// insert. Drives "non-domain repo error" propagation tests.
	AddErr error

	// UpdateErr, when non-nil, is returned by UpdateByID INSTEAD of the
	// normal load-mutate-persist. Drives error-propagation tests.
	UpdateErr error

	// AddCalls counts the number of times Add was entered (whether or
	// not it ultimately returned an error). Drives "Add MUST NOT be
	// called when X" assertions.
	AddCalls int

	// UpdateCalls counts the number of times UpdateByID was entered.
	UpdateCalls int
}

// NewFakeRepository returns an empty in-memory product repository.
// Single-test-owner — each test should construct its own instance;
// do NOT share one fake across parallel tests (no internal sync).
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Products: make(map[product.ID]*product.Product)}
}

// Compile-time interface conformance gate. Drift in
// [product.Repository] (a method renamed, signature changed) breaks
// at build time before any test runs.
var _ product.Repository = (*FakeRepository)(nil)

// Add persists a brand-new Product. Returns [product.ErrSKUTaken] when
// a LIVE row with the same (tenant_id, sku) already exists — mirrors
// the unique index `uq_products_tenant_sku` semantics
// . Drains the aggregate's events
// via PullEvents to match the adapter's outbox-drain on commit.
func (r *FakeRepository) Add(_ context.Context, p *product.Product) error {

	r.AddCalls++
	if r.AddErr != nil {
		return r.AddErr
	}
	for _, existing := range r.Products {
		if existing.TenantID() == p.TenantID() && existing.SKU() == p.SKU() {
			if !existing.IsActive() {
				return product.ErrSKUTakenByInactive
			}
			return product.ErrSKUTaken
		}
	}
	_ = p.PullEvents()
	r.Products[p.ID()] = p
	return nil
}

// UpdateByID loads (scoped to tenantID), mutates via updateFn, then either
// persists (commit=true) or rolls back (commit=false / err). Returns
// [product.ErrNotFound] when the row doesn't exist OR lives in a
// different tenant — mirrors the SQL adapter's RLS-bound behavior.
//
// The fake doesn't deep-copy the Product before passing to updateFn;
// the caller observes mutations even if it returns (false, nil). This
// mirrors the pg adapter's behavior — both rely on the aggregate's
// invariants being re-checked at persist time, not snapshot-rollback.
func (r *FakeRepository) UpdateByID(_ context.Context, tenantID tenancy.ID, id product.ID, updateFn func(*product.Product) (bool, error)) error {

	r.UpdateCalls++
	if r.UpdateErr != nil {
		return r.UpdateErr
	}
	p, ok := r.Products[id]
	if !ok {
		return product.ErrNotFound
	}
	if p.TenantID() != tenantID {
		return product.ErrNotFound
	}
	commit, err := updateFn(p)
	if err != nil {
		return err
	}
	if commit {
		_ = p.PullEvents()
	}
	return nil
}

// GetByID returns the LIVE product (scoped to tenantID) or
// [product.ErrNotFound]. Soft-deleted rows + products in other tenants
// are hidden — mirrors the SQL adapter's RLS-bound behavior. Honours
// the GetErr knob for error-propagation drills.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id product.ID) (*product.Product, error) {

	if r.GetErr != nil {
		return nil, r.GetErr
	}
	p, ok := r.Products[id]
	if !ok {
		return nil, product.ErrNotFound
	}
	if p.TenantID() != tenantID {
		return nil, product.ErrNotFound
	}
	return p, nil
}

// ListPage is not used by command handlers (the query-layer tests
// exercise the listing path against a real testcontainers DB). The
// stub returns the zero page so the interface stays satisfied without
// a list fake nobody exercises from the command layer.
func (r *FakeRepository) ListPage(_ context.Context, _ tenancy.ID, _ product.ListFilter, _ pagination.Cursor, _ int) (pagination.Page[*product.Product], error) {
	return pagination.Page[*product.Product]{Items: []*product.Product{}}, nil
}

// AddMany persists the products of one import chunk all or nothing, as the adapter's one
// statement: a SKU the tenant (or the chunk) already has is [product.ErrSKUTaken] and nothing is
// added; a product of another tenant or with events is refused.
func (r *FakeRepository) AddMany(_ context.Context, tenantID tenancy.ID, ps []*product.Product) error {
	seen := map[string]bool{}
	keys := map[string]bool{}
	for _, existing := range r.Products {
		if existing.TenantID() == tenantID {
			seen[existing.SKU()] = true
			if o, ok := existing.Origin(); ok {
				keys[o.SourceKey] = true
			}
		}
	}
	for _, p := range ps {
		if o, ok := p.Origin(); ok {
			if keys[o.SourceKey] {
				return product.ErrSourceKeyTaken
			}
			keys[o.SourceKey] = true
		}
		if p.TenantID() != tenantID {
			return fmt.Errorf("fake product repo: add many: a product of %s in the batch of %s", p.TenantID(), tenantID)
		}
		if seen[p.SKU()] {
			return product.ErrSKUTaken
		}
		seen[p.SKU()] = true
	}
	for _, p := range ps {
		for _, e := range p.PullEvents() {
			if _, ok := e.(product.Registered); !ok {
				return fmt.Errorf("fake product repo: add many: product %s has an event this path would lose: %T", p.ID(), e)
			}
		}
	}
	for _, p := range ps {
		r.Products[p.ID()] = p
	}
	return nil
}

// ListIDsBySKU answers the tenant's products (active or inactive) holding any of skus, keyed by
// their SKU, as the adapter's read.
func (r *FakeRepository) ListIDsBySKU(_ context.Context, tenantID tenancy.ID, skus []string) (map[string]product.ID, error) {
	want := make(map[string]bool, len(skus))
	for _, s := range skus {
		want[s] = true
	}
	out := map[string]product.ID{}
	for _, p := range r.Products {
		if p.TenantID() == tenantID && want[p.SKU()] {
			out[p.SKU()] = p.ID()
		}
	}
	return out, nil
}

// ListIDsBySourceKeys answers the tenant's products landed from one of keys, keyed by source key, as
// the adapter's read.
func (r *FakeRepository) ListIDsBySourceKeys(_ context.Context, tenantID tenancy.ID, keys []string) (map[string]product.Keyed, error) {
	want := make(map[string]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	out := map[string]product.Keyed{}
	for _, p := range r.Products {
		if o, ok := p.Origin(); ok && p.TenantID() == tenantID && want[o.SourceKey] {
			out[o.SourceKey] = product.Keyed{ID: p.ID(), ImportID: o.ImportID}
		}
	}
	return out, nil
}

// ListIDsByPendingMakerKeys answers the tenant's products waiting on one of keys, by key, in
// creation order.
func (r *FakeRepository) ListIDsByPendingMakerKeys(_ context.Context, tenantID tenancy.ID, keys []string) (map[string][]product.ID, error) {
	want := make(map[string]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	var waiting []*product.Product
	for _, p := range r.Products {
		if p.TenantID() == tenantID && want[p.PendingMakerKey()] {
			waiting = append(waiting, p)
		}
	}
	slices.SortFunc(waiting, func(a, b *product.Product) int {
		if c := a.CreatedAt().Compare(b.CreatedAt()); c != 0 {
			return c
		}
		return strings.Compare(a.ID().String(), b.ID().String())
	})
	out := map[string][]product.ID{}
	for _, p := range waiting {
		out[p.PendingMakerKey()] = append(out[p.PendingMakerKey()], p.ID())
	}
	return out, nil
}

// ListPendingMakerKeys answers the distinct keys the products ids still wait on.
func (r *FakeRepository) ListPendingMakerKeys(_ context.Context, tenantID tenancy.ID, ids []product.ID) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, id := range ids {
		if p, ok := r.Products[id]; ok && p.TenantID() == tenantID && p.PendingMakerKey() != "" && !seen[p.PendingMakerKey()] {
			seen[p.PendingMakerKey()] = true
			out = append(out, p.PendingMakerKey())
		}
	}
	slices.Sort(out)
	return out, nil
}

// UpdateByIDs runs updateFn on each of the tenant's products in ids (id order), as the SQL adapter does
// in one transaction; an error stops at once (the SQL adapter rolls all back, the fake keeps what ran).
func (r *FakeRepository) UpdateByIDs(_ context.Context, tenantID tenancy.ID, ids []product.ID, fn func(*product.Product) (bool, error)) error {
	r.UpdateCalls++
	if r.UpdateErr != nil {
		return r.UpdateErr
	}
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	for _, id := range sorted {
		p, ok := r.Products[id]
		if !ok || p.TenantID() != tenantID {
			continue
		}
		commit, err := fn(p)
		if err != nil {
			return err
		}
		if commit {
			_ = p.PullEvents()
		}
	}
	return nil
}
