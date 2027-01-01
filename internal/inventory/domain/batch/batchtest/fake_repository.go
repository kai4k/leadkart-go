// Package batchtest provides the in-memory FakeRepository implementing
// [batch.Repository]. Used by app-layer handler tests + downstream
// integration scenarios that need a working Batch store without a
// Postgres dependency.
//
// TDL CANON (ThreeDotsLabs Wild Workouts + "Go with the Domain"):
//
//   - The fake lives in a sibling package <aggregate>test/, co-located
//     with the domain aggregate it implements an interface from. Same
//     visibility surface as the aggregate itself; no special test-side
//     plumbing.
//   - The fake is a FAITHFUL implementation of [batch.Repository] —
//     not a mock-with-canned-responses. It honors every contract
//     guarantee: ErrBatchNumberTaken on duplicate live (product_id,
//     batch_number) per the partial unique index
//     `uq_batches_product_number`, ErrNotFound on missing /
//     GetByID.
//   - Optimistic-concurrency drill: [FakeRepository.ConflictsBeforeSuccess]
//     lets a test simulate the optimistic-version UPDATE returning 0
//     rows ([batch.ErrConcurrencyConflict]) the first N commits before
//     allowing the (N+1)-th to succeed. Exercises the application-
//     layer retry loop without spinning up a real adapter.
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
package batchtest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// FakeRepository is the in-memory implementation of [batch.Repository].
// Zero-value-NOT-usable — construct via [NewFakeRepository] so the
// internal map is initialised. Single-test-owner: do NOT share one
// instance across tests; each test creates its own.
type FakeRepository struct {
	// Batches is the batch index by ID. A batch is never deleted (ADR 0073).
	Batches map[batch.ID]*batch.Batch

	// AddErr, when non-nil, is returned by Add INSTEAD of the normal
	// insert. Drives "non-domain repo error" propagation tests.
	AddErr error

	// UpdateErr, when non-nil, is returned by UpdateByID INSTEAD of the
	// normal load-mutate-persist. Drives error-propagation tests.
	UpdateErr error

	// ConflictsBeforeSuccess: when > 0, UpdateByID rejects the first N
	// commits with [batch.ErrConcurrencyConflict] before the (N+1)-th
	// commit succeeds. Drives the optimistic-concurrency retry-loop
	// test without needing goroutines — the real contention test in
	// adapters/ uses goroutines + the pg row-lock + version-check
	// machinery. Mirrors the adapter's `rowsAffected == 0 →
	// ErrConcurrencyConflict` branch.
	ConflictsBeforeSuccess int

	// AddCalls counts the number of times Add was entered. Drives
	// "Add MUST NOT be called when X" assertions.
	AddCalls int

	// UpdateCalls counts the number of times UpdateByID was entered.
	// Drives retry-loop assertions.
	UpdateCalls int
}

// NewFakeRepository returns an empty in-memory batch repository.
// Single-test-owner — each test should construct its own instance;
// do NOT share one fake across parallel tests (no internal sync).
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Batches: make(map[batch.ID]*batch.Batch)}
}

// Compile-time interface conformance gate. Drift in
// [batch.Repository] (a method renamed, signature changed) breaks
// at build time before any test runs.
var _ batch.Repository = (*FakeRepository)(nil)

// Add persists a brand-new Batch. Returns [batch.ErrBatchNumberTaken]
// when a row with the same (product_id, batch_number) already
// exists — mirrors the unique index `uq_batches_product_number`. Drains aggregate events via PullEvents to match the
// adapter's outbox-drain on commit.
func (r *FakeRepository) Add(_ context.Context, b *batch.Batch) error {

	r.AddCalls++
	if r.AddErr != nil {
		return r.AddErr
	}
	for _, existing := range r.Batches {
		if b.HasBatchNumber() && existing.ProductID() == b.ProductID() && existing.BatchNumber() == b.BatchNumber() {
			return batch.ErrBatchNumberTaken
		}
	}
	_ = b.PullEvents()
	r.Batches[b.ID()] = b
	return nil
}

// GetByProductAndNumber returns the batch the manufacturer's number names for the product in the
// tenant, or [batch.ErrNotFound] — the unique (product_id, batch_number) lookup of the adapter.
func (r *FakeRepository) GetByProductAndNumber(_ context.Context, tenantID tenancy.ID, productID product.ID, batchNumber string) (*batch.Batch, error) {
	for _, b := range r.Batches {
		if b.TenantID() == tenantID && b.ProductID() == productID && b.BatchNumber() == batchNumber {
			return b, nil
		}
	}
	return nil, batch.ErrNotFound
}

// UpdateByID loads (scoped to tenantID), mutates via fn, then either
// persists (commit=true) or rolls back (commit=false / err). Returns
// [batch.ErrNotFound] when the row doesn't exist, is soft-deleted, OR
// lives in a different tenant — mirrors the SQL adapter's RLS-bound
// behavior.
//
// Honours [FakeRepository.ConflictsBeforeSuccess] — when > 0, returns
// [batch.ErrConcurrencyConflict] and decrements the counter, mirroring
// the adapter's optimistic-version check failing under contention.
//
// The fake doesn't deep-copy the Batch before passing to fn; the
// caller observes mutations even if it returns (false, nil). This
// mirrors the pg adapter's behavior — both rely on the aggregate's
// invariants being re-checked at persist time, not snapshot-rollback.
func (r *FakeRepository) UpdateByID(_ context.Context, tenantID tenancy.ID, id batch.ID, fn func(*batch.Batch) (bool, error)) error {

	r.UpdateCalls++
	if r.UpdateErr != nil {
		return r.UpdateErr
	}
	b, ok := r.Batches[id]
	if !ok {
		return batch.ErrNotFound
	}
	if b.TenantID() != tenantID {
		return batch.ErrNotFound
	}
	// fn runs on a copy, written back only on commit: a refused change leaves the stored batch as it
	// was, as the adapter's rolled-back transaction does.
	next := *b
	commit, err := fn(&next)
	if err != nil {
		return err
	}
	if !commit {
		return nil
	}
	if r.ConflictsBeforeSuccess > 0 {
		r.ConflictsBeforeSuccess--
		// Drain emitted-but-not-persisted events to mirror the
		// adapter's behavior — the events generated during the
		// rejected attempt do NOT leak into the next retry's drain.
		_ = next.PullEvents()
		return batch.ErrConcurrencyConflict
	}
	if next.BatchNumber() != b.BatchNumber() && r.numberTaken(&next) {
		return batch.ErrBatchNumberTaken // uq_batches_product_number on a filled number
	}
	_ = next.PullEvents()
	*b = next
	return nil
}

// numberTaken reports whether another batch of b's product already has b's number.
func (r *FakeRepository) numberTaken(b *batch.Batch) bool {
	if !b.HasBatchNumber() {
		return false
	}
	for _, o := range r.Batches {
		if o.ID() != b.ID() && o.ProductID() == b.ProductID() && o.BatchNumber() == b.BatchNumber() {
			return true
		}
	}
	return false
}

// GetByID returns the batch (scoped to tenantID) or
// [batch.ErrNotFound]. Batches in other tenants are hidden — mirrors the SQL adapter's RLS-bound behavior.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id batch.ID) (*batch.Batch, error) {

	b, ok := r.Batches[id]
	if !ok {
		return nil, batch.ErrNotFound
	}
	if b.TenantID() != tenantID {
		return nil, batch.ErrNotFound
	}
	return b, nil
}

// ListByProductPage is not used by command handlers (the query-layer
// tests exercise the listing path against a real database).
// The stub returns the zero page so the interface stays satisfied
// without a list fake nobody exercises from the command layer.
func (r *FakeRepository) ListByProductPage(_ context.Context, _ tenancy.ID, _ product.ID, _ batch.ListFilter, _ pagination.Cursor, _ int) (pagination.Page[*batch.Batch], error) {
	return pagination.Page[*batch.Batch]{Items: []*batch.Batch{}}, nil
}

// ListFefoForProduct returns the live, in-stock, not-yet-expired
// batches for productID in tenantID, ordered (expiry_date ASC, id ASC)
// — mirrors the SQL adapter's
// `WHERE quantity_on_hand > 0 AND expiry_date > now`
// filter + ORDER BY clause.
//
// FEFO ordering canon: the dispatch picker pulls the soonest-to-expire
// batch first. `now` is the wall-clock instant the caller threads in;
// the fake compares strict greater-than (matches the SQL `expiry_date
// > $2`).
func (r *FakeRepository) ListFefoForProduct(_ context.Context, tenantID tenancy.ID, productID product.ID, minSellable time.Time) ([]*batch.Batch, error) {
	out := make([]*batch.Batch, 0)
	for _, b := range r.Batches {
		if b.TenantID() != tenantID {
			continue
		}
		if b.ProductID() != productID {
			continue
		}
		if b.AvailableQuantity() <= 0 || b.IsBlocked() {
			continue
		}
		if !b.HasExpiry() || b.ExpiryDate().Before(minSellable) {
			continue
		}
		if _, ok := b.MRPPaise(); !ok {
			continue // the invoice refuses a batch without an MRP (preflight M12)
		}
		if !b.HasBatchNumber() {
			continue // the invoice prints the batch number (owner 2026-12-14)
		}
		out = append(out, b)
	}
	slices.SortStableFunc(out, func(a, b *batch.Batch) int {
		if !a.ExpiryDate().Equal(b.ExpiryDate()) {
			if a.ExpiryDate().Before(b.ExpiryDate()) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID(), b.ID())
	})
	return out, nil
}

// ListIncompleteForProduct returns the product's batches FEFO leaves out only for a gap (free
// units; no expiry, or a sellable expiry and no MRP): a missing expiry first, then oldest first,
// as the adapter's query.
func (r *FakeRepository) ListIncompleteForProduct(_ context.Context, tenantID tenancy.ID, productID product.ID, minSellable time.Time) ([]*batch.Batch, error) {
	out := make([]*batch.Batch, 0)
	for _, b := range r.Batches {
		if b.TenantID() != tenantID || b.ProductID() != productID || b.AvailableQuantity() <= 0 || b.IsBlocked() {
			continue
		}
		_, hasMRP := b.MRPPaise()
		if !b.HasBatchNumber() || !b.HasExpiry() || (!hasMRP && !b.ExpiryDate().Before(minSellable)) {
			out = append(out, b)
		}
	}
	slices.SortStableFunc(out, func(a, b *batch.Batch) int {
		if a.HasBatchNumber() != b.HasBatchNumber() {
			if !a.HasBatchNumber() {
				return -1
			}
			return 1
		}
		if a.HasExpiry() != b.HasExpiry() {
			if !a.HasExpiry() {
				return -1
			}
			return 1
		}
		if c := a.CreatedAt().Compare(b.CreatedAt()); c != 0 {
			return c
		}
		return cmp.Compare(a.ID(), b.ID())
	})
	return out, nil
}

// AddMany persists the batches of one import chunk all or nothing, as the adapter's one
// statement: a batch number the product (or the chunk) already has is
// [batch.ErrBatchNumberTaken] and nothing is added; a batch of another tenant or with events is
// refused.
func (r *FakeRepository) AddMany(_ context.Context, tenantID tenancy.ID, bs []*batch.Batch) error {
	type key struct {
		product product.ID
		number  string
	}
	seen := map[key]bool{}
	keys := map[string]bool{}
	for _, existing := range r.Batches {
		if existing.HasBatchNumber() {
			seen[key{existing.ProductID(), existing.BatchNumber()}] = true
		}
		if o, ok := existing.Origin(); ok && existing.TenantID() == tenantID {
			keys[o.SourceKey] = true
		}
	}
	for _, b := range bs {
		if o, ok := b.Origin(); ok {
			if keys[o.SourceKey] {
				return batch.ErrSourceKeyTaken
			}
			keys[o.SourceKey] = true
		}
		if b.TenantID() != tenantID {
			return fmt.Errorf("fake batch repo: add many: a batch of %s in the batch of %s", b.TenantID(), tenantID)
		}
		k := key{b.ProductID(), b.BatchNumber()}
		if !b.HasBatchNumber() {
			continue // uq_batches_product_number covers numbered batches only
		}
		if seen[k] {
			return batch.ErrBatchNumberTaken
		}
		seen[k] = true
	}
	for _, b := range bs {
		for _, e := range b.PullEvents() {
			if _, ok := e.(batch.Registered); !ok {
				return fmt.Errorf("fake batch repo: add many: batch %s has an event this path would lose: %T", b.ID(), e)
			}
		}
	}
	for _, b := range bs {
		r.Batches[b.ID()] = b
	}
	return nil
}

// ListIDsByNumber answers the tenant's batches holding one of keys, as the adapter's read.
func (r *FakeRepository) ListIDsByNumber(_ context.Context, tenantID tenancy.ID, keys []batch.NumberKey) (map[batch.NumberKey]batch.ID, error) {
	want := make(map[batch.NumberKey]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	out := map[batch.NumberKey]batch.ID{}
	for _, b := range r.Batches {
		k := batch.NumberKey{ProductID: b.ProductID(), BatchNumber: b.BatchNumber()}
		if b.TenantID() == tenantID && want[k] {
			out[k] = b.ID()
		}
	}
	return out, nil
}

// ListIDsBySourceKeys answers the tenant's batches landed from one of keys, keyed by source key, as
// the adapter's read.
func (r *FakeRepository) ListIDsBySourceKeys(_ context.Context, tenantID tenancy.ID, keys []string) (map[string]batch.Keyed, error) {
	want := make(map[string]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	out := map[string]batch.Keyed{}
	for _, b := range r.Batches {
		if o, ok := b.Origin(); ok && b.TenantID() == tenantID && want[o.SourceKey] {
			out[o.SourceKey] = batch.Keyed{ID: b.ID(), ImportID: o.ImportID}
		}
	}
	return out, nil
}

// ListIDsByPendingMakerKeys answers the tenant's batches waiting on one of keys, by key, in id order.
func (r *FakeRepository) ListIDsByPendingMakerKeys(_ context.Context, tenantID tenancy.ID, keys []string) (map[string][]batch.ID, error) {
	want := make(map[string]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	var waiting []*batch.Batch
	for _, b := range r.Batches {
		if b.TenantID() == tenantID && want[b.PendingMakerKey()] {
			waiting = append(waiting, b)
		}
	}
	slices.SortFunc(waiting, func(a, b *batch.Batch) int { return strings.Compare(a.ID().String(), b.ID().String()) })
	out := map[string][]batch.ID{}
	for _, b := range waiting {
		out[b.PendingMakerKey()] = append(out[b.PendingMakerKey()], b.ID())
	}
	return out, nil
}

// ListPendingMakerKeys answers the distinct keys the batches ids still wait on.
func (r *FakeRepository) ListPendingMakerKeys(_ context.Context, tenantID tenancy.ID, ids []batch.ID) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, id := range ids {
		if b, ok := r.Batches[id]; ok && b.TenantID() == tenantID && b.PendingMakerKey() != "" && !seen[b.PendingMakerKey()] {
			seen[b.PendingMakerKey()] = true
			out = append(out, b.PendingMakerKey())
		}
	}
	slices.Sort(out)
	return out, nil
}

// UpdateByIDs runs updateFn on each of the tenant's batches in ids (id order), as the SQL adapter does
// in one transaction; an error stops at once (the SQL adapter rolls all back, the fake keeps what ran).
func (r *FakeRepository) UpdateByIDs(_ context.Context, tenantID tenancy.ID, ids []batch.ID, fn func(*batch.Batch) (bool, error)) error {
	r.UpdateCalls++
	if r.UpdateErr != nil {
		return r.UpdateErr
	}
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	for _, id := range sorted {
		b, ok := r.Batches[id]
		if !ok || b.TenantID() != tenantID {
			continue
		}
		commit, err := fn(b)
		if err != nil {
			return err
		}
		if commit {
			_ = b.PullEvents()
		}
	}
	return nil
}
