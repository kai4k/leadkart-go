//go:build integration

// arch-test:no-synctest — the second writer blocks on a real Postgres row lock across the wire protocol, which a virtual
// clock cannot advance.
// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the package's shared
// testcontainer, whose startup is bounded in TestMain.
// arch-test:no-parallel — the lead fixture truncates the shared database.
//
// The two row locks are the saga's only protection against overselling a lead and overspending an allowance (ADR 0086):
// a writer that reads the row without FOR UPDATE decides on what the other writer is about to change. Each test holds the
// first writer's transaction open, shows Postgres has the second writer queued on that lock (pgtest.RequireQueued: no
// sleep, no timing window), then lets the first finish and checks the second decided on what it left.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// A lead with one slot left sells it once: the second company's request waits for the first's, then finds the lead sold out.
func TestPlatformLeadRepository_UpdateByIDLocksTheLastSlot(t *testing.T) {
	f := newLeadFixture(t)
	now := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	if err := f.update(func(l *platformlead.PlatformLead) error {
		return l.ChangeTier(platformlead.TierStandard, 1, 50000, now)
	}); err != nil {
		t.Fatalf("one slot: %v", err)
	}
	request := func(l *platformlead.PlatformLead) error {
		return l.RequestPurchase(platformlead.PurchaseID(ids.NewV7().String()), platformlead.TenantID(ids.NewV7().String()),
			unverifiedcontact.MembershipID(ids.NewV7().String()), nil, false, now)
	}

	firstIn, release := make(chan struct{}), make(chan struct{})
	holder := make(chan uint32, 1)
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- f.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			tx, _ := pg.TxFromContext(ctx)
			holder <- tx.Conn().PgConn().PID()
			return f.repo.UpdateByID(ctx, f.id, func(l *platformlead.PlatformLead) (bool, error) {
				close(firstIn)
				select { // hold the transaction open; a test that dies first cancels ctx, which rolls it back
				case <-release:
				case <-ctx.Done():
					return false, ctx.Err()
				}
				return true, request(l)
			})
		})
	}()
	<-firstIn
	secondRead := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- f.repo.UpdateByID(t.Context(), f.id, func(l *platformlead.PlatformLead) (bool, error) {
			close(secondRead)
			return true, request(l)
		})
	}()
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(), "%platform.platform_leads%FOR UPDATE%", <-holder, secondRead); err != nil {
		close(release)
		t.Fatalf("the second request must queue behind the first's row lock (the lead is locked FOR UPDATE): %v", err)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first request: %v", err)
	}
	if err := <-secondDone; !errors.Is(err, platformlead.ErrSoldOut) {
		t.Fatalf("second request = %v, want ErrSoldOut: it must decide on the slot the first took", err)
	}
	var count int
	err := f.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		got, err := f.repo.GetByID(ctx, f.id)
		if err == nil {
			count = got.PurchaseCount()
		}
		return err
	})
	if err != nil || count != 1 {
		t.Fatalf("purchase count = %d (%v), want 1", count, err)
	}
}

// A company with one free purchase left spends it once: the second purchase's answer waits for the first's, then is declined.
func TestLeadAccountRepository_UpdateByIDLocksTheAllowance(t *testing.T) {
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewLeadAccountRepository(pool, tx)
	now := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	tenant := leadaccount.TenantID(ids.NewV7().String())
	seedComplimentaryAccount(t, repo, tenant, 1, now)

	firstIn, release := make(chan struct{}), make(chan struct{})
	holder := make(chan uint32, 1)
	firstDone := make(chan error, 1)
	var first, second leadaccount.Answer
	go func() {
		firstDone <- tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			p, _ := pg.TxFromContext(ctx)
			holder <- p.Conn().PgConn().PID()
			return repo.UpdateByID(ctx, tenant, func(a *leadaccount.LeadAccount) (bool, error) {
				close(firstIn)
				select {
				case <-release:
				case <-ctx.Done():
					return false, ctx.Err()
				}
				var err error
				first, err = a.Answer(uuid.NewString(), 50000, now)
				return err == nil, err
			})
		})
	}()
	<-firstIn
	secondRead := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- repo.UpdateByID(t.Context(), tenant, func(a *leadaccount.LeadAccount) (bool, error) {
			close(secondRead)
			var err error
			second, err = a.Answer(uuid.NewString(), 50000, now)
			return err == nil, err
		})
	}()
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(), "%platform.lead_accounts%FOR UPDATE%", <-holder, secondRead); err != nil {
		close(release)
		t.Fatalf("the second answer must queue behind the first's row lock (the account is locked FOR UPDATE): %v", err)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first answer: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second answer: %v", err)
	}
	if first.Declined() || !second.Declined() || second.DeclinedCode != leadaccount.CodeAllowanceExhausted {
		t.Fatalf("first %+v second %+v, want the first charged and the second declined: it must decide on the allowance the first spent", first, second)
	}
	a, err := repo.GetByTenant(t.Context(), tenant)
	if err != nil || a.AllowanceUsed() != 1 {
		t.Fatalf("allowance used = %d (%v), want 1", a.AllowanceUsed(), err)
	}
}
