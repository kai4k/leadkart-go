// Package platformleadtest provides the in-memory FakeRepository implementing
// [platformlead.Repository], for app-layer handler tests and integration
// scenarios that need a PlatformLead store without Postgres.
//
// TDL canon (Wild Workouts + "Go with the Domain"):
//   - Co-located in a sibling <aggregate>test/ package.
//   - Faithful contract implementation, not a canned-response mock: ErrNotFound
//     on missing IDs, event drain on each
//     commit, and pending-purchase drain into Purchases (mirrors the adapter
//     inserting lead_purchases rows).
//   - Implements the TransactionalFake contract via [FakeRepository.Snapshot]:
//     registered with FakeUnitOfWork, it rolls back on closure error to model
//     Postgres ROLLBACK under the PurchaseLead race.
//   - Single-test-owner: each test builds its own fake, so t.Parallel is safe
//     without sync. Sync here would also trip TestArch_NoGoroutinesInDomain
//     (domain is concurrency-free — Bryan Mills, "Rethinking Concurrency").
//
// Fakes over mocks ("Go with the Domain" ch. 8): mocks couple tests to the
// SUT's call pattern, fakes couple to the contract — refactors leave fake tests
// green.
package platformleadtest

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// FakeRepository is the in-memory [platformlead.Repository]. Construct via
// [NewFakeRepository] (zero value unusable). Single-test-owner: do not share
// across tests.
type FakeRepository struct {
	// Store indexes live leads by ID. A lead carries its buyer set in-memory;
	// RecordPurchase appends to it, so subsequent loads see prior buyers.
	Store map[platformlead.ID]*platformlead.PlatformLead

	// Purchases collects the LeadPurchase rows drained on each committed
	// RecordPurchase — the in-memory stand-in for platform.lead_purchases.
	Purchases []*platformlead.LeadPurchase

	// DrainedEvents collects events pulled at Add and committed UpdateByID.
	DrainedEvents []platformlead.Event

	// FailAddOnce, when non-nil, makes the next Add return it (and clears
	// itself) instead of persisting. Drives rollback regression tests that
	// need the co-written lead Add to fail inside a UoW closure — mirrors a
	// Postgres INSERT error (e.g. 23505) aborting the tx.
	FailAddOnce error
}

// NewFakeRepository returns an empty in-memory lead repository. Single-test-owner:
// each test builds its own; no internal sync.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{
		Store: make(map[platformlead.ID]*platformlead.PlatformLead),
	}
}

// Contract gate: interface drift breaks the build before any test runs.
var _ platformlead.Repository = (*FakeRepository)(nil)

// Add persists a new lead and drains its events into DrainedEvents.
func (r *FakeRepository) Add(_ context.Context, l *platformlead.PlatformLead) error {

	if r.FailAddOnce != nil {
		err := r.FailAddOnce
		r.FailAddOnce = nil
		return err
	}
	for _, held := range r.Store {
		if held.ID() == l.ID() || held.SourceContactID() == l.SourceContactID() {
			return platformlead.ErrExists
		}
	}
	r.Store[l.ID()] = l
	r.DrainedEvents = append(r.DrainedEvents, l.PullEvents()...)
	return nil
}

// UpdateByID loads, applies updateFn, and on persist drains events + pending
// purchases. Returns [platformlead.ErrNotFound] when the row is absent.
//
// The callback works on a copy, stored only when it answers (true, nil): a failed callback keeps no changes, as a
// rolled-back Postgres statement does; the FakeUnitOfWork rolls the rest of the unit back via Snapshot.
func (r *FakeRepository) UpdateByID(
	_ context.Context,
	id platformlead.ID,
	updateFn func(*platformlead.PlatformLead) (bool, error),
) error {

	stored, ok := r.Store[id]
	if !ok {
		return platformlead.ErrNotFound
	}
	l := clone(stored)
	shouldPersist, err := updateFn(l)
	if err != nil {
		return err
	}
	if !shouldPersist {
		return nil
	}
	r.Store[id] = l
	r.Purchases = append(r.Purchases, l.PullNewPurchases()...)
	l.PullChangedPurchases()
	r.DrainedEvents = append(r.DrainedEvents, l.PullEvents()...)
	return nil
}

// GetByID returns the lead or [platformlead.ErrNotFound].
func (r *FakeRepository) GetByID(
	_ context.Context, id platformlead.ID,
) (*platformlead.PlatformLead, error) {

	l, ok := r.Store[id]
	if !ok {
		return nil, platformlead.ErrNotFound
	}
	return clone(l), nil
}

// Snapshot satisfies the platformtest.TransactionalFake contract. It captures
// Store (deep-copied, buyer set included), Purchases, and DrainedEvents; the
// returned closure restores them on error, modelling Postgres ROLLBACK so an
// in-place RecordPurchase doesn't leak past a rolled-back tx.
func (r *FakeRepository) Snapshot() func() {

	store := make(map[platformlead.ID]*platformlead.PlatformLead, len(r.Store))
	for k, v := range r.Store {
		store[k] = clone(v)
	}
	purchases := make([]*platformlead.LeadPurchase, len(r.Purchases))
	copy(purchases, r.Purchases)
	drained := make([]platformlead.Event, len(r.DrainedEvents))
	copy(drained, r.DrainedEvents)
	return func() {
		r.Store = store
		r.Purchases = purchases
		r.DrainedEvents = drained
	}
}

// copyPurchases deep-copies a lead's purchase rows so a rolled-back tx does not keep a purchase's later state.
func copyPurchases(in []*platformlead.LeadPurchase) []*platformlead.LeadPurchase {
	out := make([]*platformlead.LeadPurchase, len(in))
	for i, p := range in {
		out[i] = platformlead.PurchaseFromDB(p.Snapshot())
	}
	return out
}

// Publish is a valid publication of a lead in the standard tier (limit 6, base price 500.00 rupees) for tests.
func Publish() platformlead.Publish {
	return platformlead.Publish{
		Tier: platformlead.TierStandard, SaleLimit: 6, BasePricePaisa: 50000, VerifiedVia: platformlead.ViaCall,
	}
}

// Listing is the listing facts of a listed lead with the sale limit and no purchases, for a Snapshot literal.
func Listing(saleLimit int) platformlead.ListingSnapshot {
	return platformlead.ListingSnapshot{
		State: platformlead.Listed, SaleLimit: saleLimit, BasePricePaisa: 50000, CurrentPricePaisa: 50000,
		VerifiedVia: platformlead.ViaCall, Version: 1,
	}
}

// Buy takes a slot for the company and confirms the purchase at the amount: the interim of the purchase saga for
// tests that only need a lead with buyers.
func Buy(l *platformlead.PlatformLead, id string, tenant platformlead.TenantID, by unverifiedcontact.MembershipID, amountPaisa int64, now time.Time) error {
	if err := l.RequestPurchase(platformlead.PurchaseID(id), tenant, by, now); err != nil {
		return err
	}
	_, err := l.ConfirmPurchase(platformlead.PurchaseID(id), "paid", amountPaisa, now)
	return err
}

// HasBuyer reports whether the company holds a purchase of the lead that did not fail.
func HasBuyer(l *platformlead.PlatformLead, tenant platformlead.TenantID) bool {
	for _, p := range l.Purchases() {
		if p.TenantID() == tenant && p.State() != platformlead.PurchaseFailed {
			return true
		}
	}
	return false
}

// clone is a deep copy of a lead, buyer set included: a reader never holds the stored aggregate, and a callback that
// fails leaves the stored lead as it was (Postgres rolls the statement back).
func clone(v *platformlead.PlatformLead) *platformlead.PlatformLead {
	return platformlead.UnmarshalFromDB(platformlead.Snapshot{
		ID:                     v.ID(),
		SourceContactID:        v.SourceContactID(),
		Form:                   v.Form(),
		GstVerified:            v.GstVerified(),
		Tier:                   v.Tier(),
		Listing:                v.Listing(),
		Purchases:              copyPurchases(v.Purchases()),
		VerifiedAt:             v.VerifiedAt(),
		VerifiedByMembershipID: v.VerifiedByMembershipID(),
		CreatedAt:              v.CreatedAt(),
	})
}

// LeadIDsByMobile implements [platformlead.MobileFinder]: the ids of the stored leads holding the number, oldest first.
func (r *FakeRepository) LeadIDsByMobile(_ context.Context, mobile string) ([]platformlead.ID, error) {
	var found []*platformlead.PlatformLead
	for _, l := range r.Store {
		if l.Form().MobileE164() == mobile {
			found = append(found, l)
		}
	}
	slices.SortFunc(found, func(a, b *platformlead.PlatformLead) int {
		return cmp.Or(a.CreatedAt().Compare(b.CreatedAt()), strings.Compare(a.ID().String(), b.ID().String()))
	})
	out := make([]platformlead.ID, 0, len(found))
	for _, l := range found {
		out = append(out, l.ID())
	}
	return out, nil
}

var _ platformlead.MobileFinder = (*FakeRepository)(nil)

// LeadIDByPurchase implements [platformlead.PurchaseLeadFinder] over the stored leads' purchases.
func (r *FakeRepository) LeadIDByPurchase(_ context.Context, id platformlead.PurchaseID) (platformlead.ID, error) {
	for _, l := range r.Store {
		if _, ok := l.Purchase(id); ok {
			return l.ID(), nil
		}
	}
	return "", platformlead.ErrNotFound
}
