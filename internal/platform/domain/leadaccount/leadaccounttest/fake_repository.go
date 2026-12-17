// Package leadaccounttest provides the in-memory FakeRepository implementing [leadaccount.Repository], for
// app-layer tests that need a working lead-account store without Postgres. It is a faithful implementation, not a
// mock: UpdateByID hands the closure a fresh copy, writes it only on (true, nil), appends its entries with the
// ledger's one-answer-per-purchase uniqueness ([leadaccount.ErrEntryExists] writes nothing) and drains events.
//
// Single-test-owner: construct one per test; no internal sync (a domain-co-located package must stay
// goroutine-free, TestArch_NoGoroutinesInDomain).
package leadaccounttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

type entryKey = string // the purchase: the ledger holds one answer per purchase

// FakeRepository is the in-memory [leadaccount.Repository].
type FakeRepository struct {
	// Store holds the committed snapshot per company.
	Store map[leadaccount.TenantID]leadaccount.Snapshot
	// Entries is the append-only ledger.
	Entries []leadaccount.Entry
	// DrainedEvents captures events pulled off the aggregate at commit time.
	DrainedEvents []leadaccount.Event

	seen map[entryKey]struct{}
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: map[leadaccount.TenantID]leadaccount.Snapshot{}, seen: map[entryKey]struct{}{}}
}

var _ leadaccount.Repository = (*FakeRepository)(nil)

func snapshotOf(a *leadaccount.LeadAccount) leadaccount.Snapshot {
	return leadaccount.Snapshot{
		TenantID: a.TenantID(), CompanyName: a.CompanyName(), CompanySlug: a.CompanySlug(), BalancePaisa: a.BalancePaisa(),
		Entitlement: a.Entitlement(), AllowanceUsed: a.AllowanceUsed(), UsedOn: a.UsedOn(), UsedToday: a.UsedToday(),
		Version: a.Version(), CreatedAt: a.CreatedAt(), UpdatedAt: a.UpdatedAt(),
		EntitlementSetAt: a.EntitlementSetAt(), EntitlementSetBy: a.EntitlementSetBy(),
	}
}

// GetByTenant returns a fresh copy or [leadaccount.ErrNotFound].
func (r *FakeRepository) GetByTenant(_ context.Context, id leadaccount.TenantID) (*leadaccount.LeadAccount, error) {
	s, ok := r.Store[id]
	if !ok {
		return nil, leadaccount.ErrNotFound
	}
	return leadaccount.UnmarshalFromDB(s), nil
}

// Add stores the first account, or [leadaccount.ErrExists].
func (r *FakeRepository) Add(_ context.Context, a *leadaccount.LeadAccount) error {
	if _, ok := r.Store[a.TenantID()]; ok {
		return leadaccount.ErrExists
	}
	r.Store[a.TenantID()] = snapshotOf(a)
	r.DrainedEvents = append(r.DrainedEvents, a.PullEvents()...)
	return nil
}

// UpdateByID mirrors the adapter: entries first (a duplicate writes nothing), then the row, then events.
func (r *FakeRepository) UpdateByID(_ context.Context, id leadaccount.TenantID, fn func(*leadaccount.LeadAccount) (bool, error)) error {
	s, ok := r.Store[id]
	if !ok {
		return leadaccount.ErrNotFound
	}
	a := leadaccount.UnmarshalFromDB(s)
	commit, err := fn(a)
	if err != nil {
		return err
	}
	if !commit {
		return nil
	}
	entries := a.PullEntries()
	for _, e := range entries {
		if _, dup := r.seen[e.PurchaseID]; dup {
			return leadaccount.ErrEntryExists
		}
	}
	for _, e := range entries {
		r.seen[e.PurchaseID] = struct{}{}
		r.Entries = append(r.Entries, e)
	}
	r.Store[id] = snapshotOf(a)
	r.DrainedEvents = append(r.DrainedEvents, a.PullEvents()...)
	return nil
}

// Snapshot satisfies the transactional-fake contract for closure-error rollback.
func (r *FakeRepository) Snapshot() func() {
	store := make(map[leadaccount.TenantID]leadaccount.Snapshot, len(r.Store))
	for k, v := range r.Store {
		store[k] = v
	}
	entries := append([]leadaccount.Entry(nil), r.Entries...)
	events := append([]leadaccount.Event(nil), r.DrainedEvents...)
	seen := make(map[entryKey]struct{}, len(r.seen))
	for k := range r.seen {
		seen[k] = struct{}{}
	}
	return func() { r.Store, r.Entries, r.DrainedEvents, r.seen = store, entries, events, seen }
}

// GetEntryByPurchase returns the recorded answer for a purchase, or [leadaccount.ErrEntryNotFound].
func (r *FakeRepository) GetEntryByPurchase(_ context.Context, id leadaccount.TenantID, purchaseID string) (leadaccount.Entry, error) {
	for _, e := range r.Entries {
		if e.PurchaseID == purchaseID && e.TenantID == id {
			return e, nil
		}
	}
	return leadaccount.Entry{}, leadaccount.ErrEntryNotFound
}
