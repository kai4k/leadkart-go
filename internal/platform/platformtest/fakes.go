// Package platformtest provides cross-cutting Platform test doubles: UoW,
// Outbox, and the [TransactionalFake] contract the rollback-aware UoW snapshots.
//
// Per-aggregate fakes live in their canonical `<aggregate>test/` directories
// (TDL Wild Workouts canon, co-located with the aggregate). The aliases below
// preserve the `platformtest.FakeXRepository` import surface for existing tests.
package platformtest

import (
	"github.com/jackc/pgx/v5/pgconn"

	"context"
	"sync"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload/contactuploadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact/donotcontacttest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact/unverifiedcontacttest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall/verificationcalltest"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// ----- per-aggregate fake aliases ------------------------------------------

// FakeUnverifiedContactRepository aliases the canonical
// [unverifiedcontacttest.FakeRepository], re-exported for existing callers.
type FakeUnverifiedContactRepository = unverifiedcontacttest.FakeRepository

// NewFakeUnverifiedContactRepository forwards to the canonical constructor.
func NewFakeUnverifiedContactRepository() *FakeUnverifiedContactRepository {
	return unverifiedcontacttest.NewFakeRepository()
}

// FakeVerificationCallRepository aliases the canonical
// [verificationcalltest.FakeRepository].
type FakeVerificationCallRepository = verificationcalltest.FakeRepository

// NewFakeVerificationCallRepository forwards to the canonical constructor.
func NewFakeVerificationCallRepository() *FakeVerificationCallRepository {
	return verificationcalltest.NewFakeRepository()
}

// FakePlatformLeadRepository aliases the canonical
// [platformleadtest.FakeRepository].
type FakePlatformLeadRepository = platformleadtest.FakeRepository

// NewFakePlatformLeadRepository forwards to the canonical constructor.
func NewFakePlatformLeadRepository() *FakePlatformLeadRepository {
	return platformleadtest.NewFakeRepository()
}

// FakeLeadAccountRepository aliases the canonical
// [leadaccounttest.FakeRepository].
type FakeLeadAccountRepository = leadaccounttest.FakeRepository

// NewFakeLeadAccountRepository forwards to the canonical constructor.
func NewFakeLeadAccountRepository() *FakeLeadAccountRepository {
	return leadaccounttest.NewFakeRepository()
}

// ----- FakeUnitOfWork -------------------------------------------------------

// FakeUnitOfWork runs fn synchronously and models transactional rollback
// against any registered fake. Production Postgres rolls back the debit when
// the platformlead UPDATE returns ErrAlreadySold in the same WithinTx closure;
// the fake must mirror that or tests miss "loser was debited" regressions
// (finding H10).
//
// Usage:
//
//	accounts := platformtest.NewFakeLeadAccountRepository()
//	leads   := platformtest.NewFakePlatformLeadRepository()
//	uow := platformtest.NewFakeUnitOfWork(credits, leads)
//
// Any fake mutating state across WithinTx boundaries must implement
// TransactionalFake and be registered. The zero value works for single-write
// flows that don't need rollback (no fakes registered = closure-only).
type FakeUnitOfWork struct {
	fakes []TransactionalFake
}

// TransactionalFake is the rollback-aware contract a fake implements so the
// FakeUoW can undo its mutations on closure error.
type TransactionalFake interface {
	// Snapshot captures pre-tx state. The returned closure restores it and
	// is called at most once (only when the closure errors).
	Snapshot() (restore func())
}

// NewFakeUnitOfWork returns a UoW that snapshots each registered fake at
// WithinTx entry and restores them on closure error.
func NewFakeUnitOfWork(fakes ...TransactionalFake) *FakeUnitOfWork {
	return &FakeUnitOfWork{fakes: fakes}
}

// WithinTx satisfies [pg.UnitOfWork]: snapshots all registered fakes before fn,
// and on closure error restores them (modelling Postgres ROLLBACK).
func (u *FakeUnitOfWork) WithinTx(ctx context.Context, _ pg.TxScope, fn func(ctx context.Context) error) error {
	restores := make([]func(), 0, len(u.fakes))
	for _, f := range u.fakes {
		restores = append(restores, f.Snapshot())
	}
	err := fn(ctx)
	if err != nil {
		for _, r := range restores {
			r()
		}
	}
	return err
}

// ----- FakeTierReader -------------------------------------------------------

// FakeTierReader is a stand-in command.TierReader. Default config mirrors the
// standard tier seed (base 50000 paise, limit 6) so first-buyer pricing is
// 50000. Set Cfg to override.
type FakeTierReader struct {
	Cfg platformlead.TierConfig
}

// NewFakeTierReader returns a reader with the standard-tier defaults.
func NewFakeTierReader() *FakeTierReader {
	return &FakeTierReader{Cfg: platformlead.TierConfig{
		Code:             platformlead.TierStandard,
		DefaultSaleLimit: 6,
		BasePricePaisa:   50000,
	}}
}

// GetTier returns the configured tier config regardless of the requested tier.
func (r *FakeTierReader) GetTier(_ context.Context, _ platformlead.Tier) (platformlead.TierConfig, error) {
	return r.Cfg, nil
}

// ----- FakeOutbox ----------------------------------------------------------

// FakeOutbox captures enqueued events for assertions. Goroutine-safe.
type FakeOutbox struct {
	mu     sync.Mutex
	Events []integrationevents.Event
}

// NewFakeOutbox returns an empty fake.
func NewFakeOutbox() *FakeOutbox { return &FakeOutbox{} }

// EnqueueInTx satisfies the app-layer OutboxEnqueuer interface.
func (f *FakeOutbox) EnqueueInTx(_ context.Context, events ...integrationevents.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Events = append(f.Events, events...)
	return nil
}

// Reset clears recorded events between sub-tests.
func (f *FakeOutbox) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Events = nil
}

// ----- compile-time conformance assertions ---------------------------------

var (
	_ pg.UnitOfWork     = (*FakeUnitOfWork)(nil)
	_ TransactionalFake = (*FakeLeadAccountRepository)(nil)
	_ TransactionalFake = (*FakePlatformLeadRepository)(nil)
	_ TransactionalFake = (*FakeOutbox)(nil)
	_ TransactionalFake = (*FakeUnverifiedContactRepository)(nil)
)

// Pins the query import while fakes ship ahead of the read-model adapter.
var _ = query.UnverifiedContactView{}

// Snapshot makes the outbox transactional: events enqueued in a unit of work that fails are gone, as the outbox row is
// rolled back with its transaction.
func (f *FakeOutbox) Snapshot() func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := append([]integrationevents.Event(nil), f.Events...)
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.Events = kept
	}
}

// ----- marketplace read model fake -----------------------------------------

// FakeMarketplace is the marketplace browse and lead read models over fixed rows: it answers the rows it holds (at most
// limit) whatever the sort, filter and cursor, and keeps the last call so a test can see what the port asked for.
type FakeMarketplace struct {
	mu      sync.Mutex
	Leads   []query.MarketplaceLead
	Details map[platformlead.ID]query.MarketplaceLeadDetail
	// DetailReads counts the full detail reads, Probes the light existence reads.
	DetailReads int
	Probes      int
	LastCall    FakeBrowseCall
}

// FakeBrowseCall is what the last browse was asked.
type FakeBrowseCall struct {
	Tenant platformlead.TenantID
	Sort   string
	Filter query.MarketplaceFilter
	Cursor string
	Limit  int
}

// NewFakeMarketplace returns an empty fake.
func NewFakeMarketplace() *FakeMarketplace {
	return &FakeMarketplace{Details: map[platformlead.ID]query.MarketplaceLeadDetail{}}
}

var (
	_ query.MarketplaceBrowser    = (*FakeMarketplace)(nil)
	_ query.MarketplaceLeadGetter = (*FakeMarketplace)(nil)
	_ query.MarketplaceLeadProber = (*FakeMarketplace)(nil)
)

// BrowseMarketplace answers the rows it holds.
func (f *FakeMarketplace) BrowseMarketplace(_ context.Context, tenant platformlead.TenantID, sort listquery.Sort, flt query.MarketplaceFilter, cursor pagination.Cursor, limit int) ([]query.MarketplaceLead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.LastCall = FakeBrowseCall{Tenant: tenant, Sort: sort.String(), Filter: flt, Cursor: cursor.ID, Limit: limit}
	return f.Leads[:min(limit, len(f.Leads))], nil
}

// GetMarketplaceLead answers the detail it holds, or [platformlead.ErrNotFound].
func (f *FakeMarketplace) GetMarketplaceLead(_ context.Context, _ platformlead.TenantID, id platformlead.ID) (query.MarketplaceLeadDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.DetailReads++
	d, ok := f.Details[id]
	if !ok {
		return query.MarketplaceLeadDetail{}, platformlead.ErrNotFound
	}
	return d, nil
}

// MarketplaceLeadVisible answers whether it holds the lead's detail.
func (f *FakeMarketplace) MarketplaceLeadVisible(_ context.Context, _ platformlead.TenantID, id platformlead.ID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Probes++
	_, ok := f.Details[id]
	return ok, nil
}

// ----- purchases and statement read model fakes -----------------------------

// FakePurchases is the My purchases read model over fixed records: it answers the records it holds (at most limit)
// whatever the sort, filter and cursor, and keeps the last call so a test can see what the port asked for.
type FakePurchases struct {
	mu       sync.Mutex
	Records  []query.PurchaseRecord
	LastCall FakePurchasesCall
}

// FakePurchasesCall is what the last list was asked.
type FakePurchasesCall struct {
	Tenant platformlead.TenantID
	Only   *unverifiedcontact.MembershipID
	Sort   string
	Filter query.PurchaseFilter
	Cursor string
	Limit  int
}

var _ query.PurchaseLister = (*FakePurchases)(nil)

// ListPurchases answers the records it holds.
func (f *FakePurchases) ListPurchases(_ context.Context, tenant platformlead.TenantID, only *unverifiedcontact.MembershipID, sort listquery.Sort, flt query.PurchaseFilter, cursor pagination.Cursor, limit int) ([]query.PurchaseRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.LastCall = FakePurchasesCall{Tenant: tenant, Only: only, Sort: sort.String(), Filter: flt, Cursor: cursor.ID, Limit: limit}
	return f.Records[:min(limit, len(f.Records))], nil
}

// FakeWalletEntries is the allowance statement read model over fixed entries, like [FakePurchases].
type FakeWalletEntries struct {
	mu       sync.Mutex
	Entries  []query.WalletEntry
	LastCall FakeWalletEntriesCall
}

// FakeWalletEntriesCall is what the last statement read was asked.
type FakeWalletEntriesCall struct {
	Tenant leadaccount.TenantID
	Sort   string
	Filter query.WalletEntryFilter
	Cursor string
	Limit  int
}

var _ query.WalletEntryReader = (*FakeWalletEntries)(nil)

// ListWalletEntries answers the entries it holds.
func (f *FakeWalletEntries) ListWalletEntries(_ context.Context, tenant leadaccount.TenantID, sort listquery.Sort, flt query.WalletEntryFilter, cursor pagination.Cursor, limit int) ([]query.WalletEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.LastCall = FakeWalletEntriesCall{Tenant: tenant, Sort: sort.String(), Filter: flt, Cursor: cursor.ID, Limit: limit}
	return f.Entries[:min(limit, len(f.Entries))], nil
}

// FakeMobileRegistry aliases the canonical in-memory mobile registry.
type FakeMobileRegistry = unverifiedcontacttest.FakeMobileRegistry

// NewFakeMobileRegistry forwards to the canonical constructor.
func NewFakeMobileRegistry(contacts *FakeUnverifiedContactRepository) *FakeMobileRegistry {
	return unverifiedcontacttest.NewFakeMobileRegistry(contacts)
}

// FakeDoNotContactRepository aliases the canonical in-memory do-not-contact register.
type FakeDoNotContactRepository = donotcontacttest.FakeRepository

// NewFakeDoNotContactRepository answers the register the fake contacts read their mark from: the contacts and the register
// are one store of marks, as the adapter's contacts read the register under the number's lock.
func NewFakeDoNotContactRepository(contacts *FakeUnverifiedContactRepository) *FakeDoNotContactRepository {
	return contacts.Numbers
}

// FakeContactUploadRepository aliases the canonical [contactuploadtest.FakeRepository].
type FakeContactUploadRepository = contactuploadtest.FakeRepository

// NewFakeContactUploadRepository forwards to the canonical constructor.
func NewFakeContactUploadRepository() *FakeContactUploadRepository {
	return contactuploadtest.NewFakeRepository()
}

// DBError is the driver's error for a SQLSTATE, for app tests, which may not import the driver.
func DBError(code string) error { return &pgconn.PgError{Code: code} }

// FakeOwnCustomers is an in-memory [command.OwnCustomerChecker]: it hides the leads it names.
type FakeOwnCustomers map[platformlead.ID]bool

// HidesLead answers whether the lead is named.
func (f FakeOwnCustomers) HidesLead(_ context.Context, _ platformlead.TenantID, lead platformlead.ID) (bool, error) {
	return f[lead], nil
}
