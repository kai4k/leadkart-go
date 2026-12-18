//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts + package-level
//   `task ci:test:int -timeout=15m` already bound execution.
//
// arch-test:raw-sql-justified — the visibility tests read the lead table as a company would, bypassing the repository,
//   to count the rows its scope shows.
//
// SQL-contract coverage (ADR 0062): the listing columns a lead keeps, who sees a lead (RLS: listed with a slot left,
// or a purchase of one's own that did not fail) and the listing-change event written with the change.

package adapters_test

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

type leadFixture struct {
	t    *testing.T
	tx   *pg.Transactor
	repo *adapters.PlatformLeadRepository
	id   platformlead.ID
}

func newLeadFixture(t *testing.T) leadFixture {
	t.Helper()
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewPlatformLeadRepository(pool, tx, adapters.WithPhoneKeyer(adapters.NewPhoneKeyer([]byte("test-secret"))))
	id := seedPlatformLead(t, repo, adapters.NewUnverifiedContactRepository(pool, tx), tx)
	return leadFixture{t: t, tx: tx, repo: repo, id: id}
}

func (f leadFixture) update(fn func(*platformlead.PlatformLead) error) error {
	return f.repo.UpdateByID(f.t.Context(), f.id, func(l *platformlead.PlatformLead) (bool, error) { return true, fn(l) })
}

// visibleTo reports whether the company's scope shows the lead row.
func (f leadFixture) visibleTo(tenant platformlead.TenantID) bool {
	f.t.Helper()
	var n int
	err := f.tx.WithinTxPgxTenant(f.t.Context(), tenant.String(), func(ctx context.Context, p pgx.Tx) error {
		return p.QueryRow(ctx, `SELECT count(*) FROM platform.platform_leads WHERE id = $1`, f.id.String()).Scan(&n)
	})
	if err != nil {
		f.t.Fatalf("tenant read: %v", err)
	}
	return n == 1
}

func TestPlatformLeadRepository_WritesListingColumns(t *testing.T) {
	// arch-test:no-parallel — uses TruncateAll
	f := newLeadFixture(t)
	got, err := f.repo.GetByID(t.Context(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	li := got.Listing()
	if li.State != platformlead.Listed || li.SaleLimit != 6 || li.BasePricePaisa != 50000 || li.CurrentPricePaisa != 50000 || li.Version != 1 {
		t.Errorf("listing = %+v", li)
	}
	if got.OrderValueRank() != 2 {
		t.Errorf("rank = %d", got.OrderValueRank())
	}
	var tokens []string
	var keyLen int
	err = f.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		p, _ := pg.TxFromContext(ctx)
		return p.QueryRow(ctx, `SELECT search_tokens, coalesce(length(phone_key), 0) FROM platform.platform_leads WHERE id = $1`, f.id.String()).Scan(&tokens, &keyLen)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 3 || tokens[0] != "antibiotics" || keyLen != 32 {
		t.Errorf("search tokens %v phone key length %d, want the lower-cased city, district, state and ranges and a 32-byte key", tokens, keyLen)
	}
}

func TestPlatformLeadRepository_PurchaseSagaRoundTrip(t *testing.T) {
	// arch-test:no-parallel — uses TruncateAll
	f := newLeadFixture(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	member := unverifiedcontact.MembershipID(ids.NewV7().String())
	pid := platformlead.PurchaseID(ids.NewV7().String())
	now := nowUTC()
	if err := f.update(func(l *platformlead.PlatformLead) error {
		return l.RequestPurchase(pid, tenant, member, now)
	}); err != nil {
		t.Fatalf("request: %v", err)
	}
	requireCountIsNonFailedRows(t, "a request")
	if err := f.update(func(l *platformlead.PlatformLead) error {
		p, _ := l.Purchase(pid)
		if p.State() != platformlead.PurchasePending || l.PurchaseCount() != 1 {
			t.Errorf("hydrated pending purchase = %+v, count %d", p.Snapshot(), l.PurchaseCount())
		}
		_, err := l.FailPurchase(pid, "allowance_exhausted", now)
		return err
	}); err != nil {
		t.Fatalf("fail: %v", err)
	}
	got, _ := f.repo.GetByID(t.Context(), f.id)
	if got.PurchaseCount() != 0 {
		t.Errorf("PurchaseCount after a failed purchase = %d, want 0", got.PurchaseCount())
	}
	requireCountIsNonFailedRows(t, "a failure")
	again := platformlead.PurchaseID(ids.NewV7().String())
	// A failed purchase is kept and does not block the next request.
	if err := f.update(func(l *platformlead.PlatformLead) error {
		p, _ := l.Purchase(pid)
		if p.State() != platformlead.PurchaseFailed || p.FailureCode() != "allowance_exhausted" {
			t.Errorf("hydrated failed purchase = %+v", p.Snapshot())
		}
		return l.RequestPurchase(again, tenant, member, now)
	}); err != nil {
		t.Fatalf("request after a failed purchase: %v", err)
	}
	requireCountIsNonFailedRows(t, "a request after a failure")
	if err := f.update(func(l *platformlead.PlatformLead) error {
		_, err := l.ConfirmPurchase(again, "complimentary", 0, now)
		return err
	}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	requireCountIsNonFailedRows(t, "a confirmation")
}

func TestRLS_UnlistedLeadInvisibleToNonOwner(t *testing.T) {
	// arch-test:no-parallel — uses TruncateAll
	f := newLeadFixture(t)
	owner := platformlead.TenantID(ids.NewV7().String())
	other := platformlead.TenantID(ids.NewV7().String())
	pid := platformlead.PurchaseID(ids.NewV7().String())
	now := nowUTC()
	if !f.visibleTo(other) {
		t.Fatal("a listed lead with a slot left must be visible to a company")
	}
	if err := f.update(func(l *platformlead.PlatformLead) error {
		if err := l.RequestPurchase(pid, owner, unverifiedcontact.MembershipID(ids.NewV7().String()), now); err != nil {
			return err
		}
		if _, err := l.ConfirmPurchase(pid, "complimentary", 0, now); err != nil {
			return err
		}
		return l.Unlist("sold by mistake", now)
	}); err != nil {
		t.Fatal(err)
	}
	if f.visibleTo(other) {
		t.Error("an unlisted lead is visible to a company that does not own it")
	}
	if !f.visibleTo(owner) {
		t.Error("an unlisted lead must stay visible to the company that bought it")
	}
}

func TestRLS_SoldOutLeadVisibleToItsBuyer(t *testing.T) {
	// arch-test:no-parallel — uses TruncateAll
	f := newLeadFixture(t)
	buyer := platformlead.TenantID(ids.NewV7().String())
	other := platformlead.TenantID(ids.NewV7().String())
	pid := platformlead.PurchaseID(ids.NewV7().String())
	now := nowUTC()
	if err := f.update(func(l *platformlead.PlatformLead) error {
		if err := l.ChangeTier(platformlead.TierPremium, 1, 200000, now); err != nil {
			return err
		}
		if err := l.RequestPurchase(pid, buyer, unverifiedcontact.MembershipID(ids.NewV7().String()), now); err != nil {
			return err
		}
		_, err := l.ConfirmPurchase(pid, "paid", 200000, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if f.visibleTo(other) {
		t.Error("a sold out lead is visible to a company that did not buy it")
	}
	if !f.visibleTo(buyer) {
		t.Error("a sold out lead must stay visible to its buyer")
	}
	// A pending purchase of a company that is then refused hides the lead from it again.
	pid2 := platformlead.PurchaseID(ids.NewV7().String())
	if err := f.update(func(l *platformlead.PlatformLead) error {
		if err := l.ChangeTier(platformlead.TierPremium, 2, 200000, now); err != nil {
			return err
		}
		return l.RequestPurchase(pid2, other, unverifiedcontact.MembershipID(ids.NewV7().String()), now)
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.update(func(l *platformlead.PlatformLead) error {
		_, err := l.FailPurchase(pid2, "allowance_exhausted", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !f.visibleTo(other) {
		t.Error("after the slot is released the lead is listed with a slot left again")
	}
}

func TestPlatformLeadRepository_ListingChangeIsPublished(t *testing.T) {
	// arch-test:no-parallel — uses TruncateAll
	f := newLeadFixture(t)
	now := time.Now().UTC() // arch-test:wall-clock — integration fixture; no assertion pins it
	if err := f.update(func(l *platformlead.PlatformLead) error { return l.Unlist("duplicate", now) }); err != nil {
		t.Fatal(err)
	}
	fix := newPlatformOutboxFixture(t)
	types := platformEventTypes(fix.forwardAndWait(t, 2)) // the verified lead, then the listing change
	if types[1] != "platform.lead_listing_changed.v1" {
		t.Errorf("event types = %v, want the listing change last", types)
	}
}

// requireCountIsNonFailedRows pins what the browse relies on to leave the purchases out of its exclusive arm: a lead's stored
// purchase_count is exactly its stored purchases that are not failed (both are written in the one save of the lead, so no settled
// state, and no read between two statements of a save, sees them apart).
func requireCountIsNonFailedRows(t *testing.T, after string) {
	t.Helper()
	var count, rows int
	if err := ownerConn(t).QueryRow(t.Context(), `SELECT pl.purchase_count, (SELECT count(*) FROM platform.lead_purchases lp WHERE lp.lead_id = pl.id AND lp.state <> 'failed')
		FROM platform.platform_leads pl`).Scan(&count, &rows); err != nil {
		t.Fatalf("read the count and the rows: %v", err)
	}
	if count != rows {
		t.Errorf("after %s: purchase_count %d, non-failed purchases %d", after, count, rows)
	}
}

// The member a buyer named and the buyer's confirmation survive the round trip: the confirm step reloads the purchase from the row and
// the purchased event carries what the row held.
func TestPlatformLeadRepository_PurchaseKeepsItsAssigneeAndConfirmation(t *testing.T) {
	// arch-test:no-parallel — uses TruncateAll
	f := newLeadFixture(t)
	tenant := platformlead.TenantID(ids.NewV7().String())
	member := unverifiedcontact.MembershipID(ids.NewV7().String())
	rep := unverifiedcontact.MembershipID(ids.NewV7().String())
	pid := platformlead.PurchaseID(ids.NewV7().String())
	require.NoError(t, f.update(func(l *platformlead.PlatformLead) error {
		return l.RequestPurchase(pid, tenant, member, nowUTC(), platformlead.AssignTo(rep), platformlead.ConfirmedInCrm())
	}))
	require.NoError(t, f.update(func(l *platformlead.PlatformLead) error {
		p, ok := l.Purchase(pid)
		require.True(t, ok)
		require.Equal(t, rep, p.AssignToMembershipID())
		require.True(t, p.ConfirmedInCrm())
		return nil
	}))
	// a purchase that named nobody reads back as none
	other := platformlead.PurchaseID(ids.NewV7().String())
	require.NoError(t, f.update(func(l *platformlead.PlatformLead) error {
		return l.RequestPurchase(other, platformlead.TenantID(ids.NewV7().String()), member, nowUTC())
	}))
	require.NoError(t, f.update(func(l *platformlead.PlatformLead) error {
		p, _ := l.Purchase(other)
		require.Empty(t, p.AssignToMembershipID())
		require.False(t, p.ConfirmedInCrm())
		return nil
	}))
}
