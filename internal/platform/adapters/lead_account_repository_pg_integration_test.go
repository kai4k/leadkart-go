//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn timeouts + package-level
//   `task ci:test:int -timeout=15m` already bound execution.
//
// SQL-contract coverage (ADR 0062): the ledger's one answer per purchase, the account row's RLS (a company
// reads its own row only) and the write path through the unit of work. Domain rules live in the leadaccount tests.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// seedComplimentaryAccount stores a company's account on a free allowance of `allowance` purchases.
func seedComplimentaryAccount(t *testing.T, repo *adapters.LeadAccountRepository, tenant leadaccount.TenantID, allowance int, now time.Time) {
	t.Helper()
	a, err := leadaccount.NewForTenant(tenant, "Seed Pharma", "seed-"+string(tenant)[:8], now)
	if err != nil {
		t.Fatalf("ctor: %v", err)
	}
	if err := repo.Add(t.Context(), a); err != nil {
		t.Fatalf("add: %v", err)
	}
	e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, &allowance, nil, nil, leadaccount.BusinessDay(now))
	if err != nil {
		t.Fatalf("entitlement: %v", err)
	}
	err = repo.UpdateByID(t.Context(), tenant, func(a *leadaccount.LeadAccount) (bool, error) {
		return true, a.ChangeEntitlement(e, ids.NewV7().String(), "pilot", now)
	})
	if err != nil {
		t.Fatalf("change entitlement: %v", err)
	}
}

func TestLeadAccountRepository_AddTwiceIsErrExists(t *testing.T) {
	t.Parallel()
	repo := adapters.NewLeadAccountRepository(platformPool(t), pg.NewTransactor(platformPool(t)))
	tenant := leadaccount.TenantID(ids.NewV7().String())
	now := time.Now().UTC() // arch-test:wall-clock — integration fixture; no assertion pins it
	a, err := leadaccount.NewForTenant(tenant, "Acme", "acme-x", now)
	if err != nil {
		t.Fatalf("ctor: %v", err)
	}
	if err := repo.Add(t.Context(), a); err != nil {
		t.Fatalf("first add: %v", err)
	}
	again, _ := leadaccount.NewForTenant(tenant, "Acme", "acme-x", now)
	if err := repo.Add(t.Context(), again); !errors.Is(err, leadaccount.ErrExists) {
		t.Fatalf("second add: got %v, want ErrExists", err)
	}
}

// TestLeadAccountRepository_EntryPerPurchaseOnce: a charge replayed for the same purchase is refused with
// ErrEntryExists and changes nothing, the allowance included.
func TestLeadAccountRepository_EntryPerPurchaseOnce(t *testing.T) {
	t.Parallel()
	repo := adapters.NewLeadAccountRepository(platformPool(t), pg.NewTransactor(platformPool(t)))
	tenant := leadaccount.TenantID(ids.NewV7().String())
	now := time.Now().UTC() // arch-test:wall-clock — integration fixture; no assertion pins it
	seedComplimentaryAccount(t, repo, tenant, 5, now)
	purchase := ids.NewV7().String()
	charge := func(a *leadaccount.LeadAccount) (bool, error) {
		_, err := a.Charge(purchase, 50000, now)
		return err == nil, err
	}

	if err := repo.UpdateByID(t.Context(), tenant, charge); err != nil {
		t.Fatalf("first charge: %v", err)
	}
	if err := repo.UpdateByID(t.Context(), tenant, charge); !errors.Is(err, leadaccount.ErrEntryExists) {
		t.Fatalf("replayed charge: got %v, want ErrEntryExists", err)
	}
	a, err := repo.GetByTenant(t.Context(), tenant)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if a.AllowanceUsed() != 1 {
		t.Errorf("allowance used = %d, want 1 (the replay must not count twice)", a.AllowanceUsed())
	}
}

// TestLeadAccountRepository_TenantReadsOwnRowOnly: under a company's scope the account table shows its own row and
// no other company's.
func TestLeadAccountRepository_TenantReadsOwnRowOnly(t *testing.T) {
	t.Parallel()
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewLeadAccountRepository(pool, tx)
	a := leadaccount.TenantID(ids.NewV7().String())
	b := leadaccount.TenantID(ids.NewV7().String())
	now := time.Now().UTC() // arch-test:wall-clock — integration fixture; no assertion pins it
	seedComplimentaryAccount(t, repo, a, 1, now)
	seedComplimentaryAccount(t, repo, b, 1, now)

	var seen []string
	err := tx.WithinTxPgxTenant(t.Context(), tenancy.ID(a), func(ctx context.Context, p pgx.Tx) error {
		for _, id := range []leadaccount.TenantID{a, b} {
			_, err := db.New(p).GetLeadAccount(ctx, pgconv.PgUUID(uuid.MustParse(id.String())))
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			seen = append(seen, id.String())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tenant read: %v", err)
	}
	if len(seen) != 1 || seen[0] != a.String() {
		t.Errorf("company %s sees %v, want only its own row", a, seen)
	}
}

// TestLeadAccountRepository_DeclineIsTheFinalAnswer: a refusal is written to the ledger like a charge (kind declined,
// amount 0, the code), and a redelivered request after staff raised the allowance finds it: ErrEntryExists, nothing
// charged, the allowance as it was.
func TestLeadAccountRepository_DeclineIsTheFinalAnswer(t *testing.T) {
	t.Parallel()
	repo := adapters.NewLeadAccountRepository(platformPool(t), pg.NewTransactor(platformPool(t)))
	tenant := leadaccount.TenantID(ids.NewV7().String())
	now := time.Now().UTC() // arch-test:wall-clock — integration fixture; no assertion pins it
	seedComplimentaryAccount(t, repo, tenant, 1, now)
	// the first purchase takes the one unit, the second is declined
	if err := repo.UpdateByID(t.Context(), tenant, func(a *leadaccount.LeadAccount) (bool, error) {
		_, err := a.Answer(ids.NewV7().String(), 50000, now)
		return err == nil, err
	}); err != nil {
		t.Fatalf("first answer: %v", err)
	}
	declined := ids.NewV7().String()
	answer := func(a *leadaccount.LeadAccount) (bool, error) {
		_, err := a.Answer(declined, 50000, now)
		return err == nil, err
	}
	if err := repo.UpdateByID(t.Context(), tenant, answer); err != nil {
		t.Fatalf("decline: %v", err)
	}
	// staff raise the allowance, the same request is redelivered
	e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, intPtr(10), nil, nil, leadaccount.BusinessDay(now))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateByID(t.Context(), tenant, func(a *leadaccount.LeadAccount) (bool, error) {
		return true, a.ChangeEntitlement(e, ids.NewV7().String(), "raised", now)
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateByID(t.Context(), tenant, answer); !errors.Is(err, leadaccount.ErrEntryExists) {
		t.Fatalf("redelivered request: got %v, want ErrEntryExists", err)
	}
	a, err := repo.GetByTenant(t.Context(), tenant)
	if err != nil {
		t.Fatal(err)
	}
	if a.AllowanceUsed() != 1 {
		t.Errorf("allowance used = %d, want 1 (the redelivery must not charge)", a.AllowanceUsed())
	}
}

func intPtr(n int) *int { return &n }
