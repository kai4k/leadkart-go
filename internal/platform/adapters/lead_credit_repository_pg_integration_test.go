//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` already bound
//   execution.
//
// arch-test:parallel-safe — fresh tenant_id per test bound via tenancy.WithID();
//   RLS isolates rows by tenant, so parallel runs can't see each other.
//
// SQL-contract coverage (ADR 0062, TDL Test Pyramid):
//   - Optimistic UPDATE ... WHERE version = $loaded returning 0 rows, and an Add of a
//     tenant that has its row → [leadcredit.ErrConflict] without aborting the tx; back the
//     handler retry loop (ADR 0059).
//   - Outbox row (TenantScoped event) written in the aggregate's tx;
//     confirms tenant_id stamping (ADR 0059, C3).
//
// Round-trip + ErrNotFound + state-transition coverage lives in
// [leadcredittest.FakeRepository].

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadcredit"
)

// seedCredit stores a tenant's row with balance 100 (version 1).
func seedCredit(t *testing.T, tx *pg.Transactor, repo *adapters.LeadCreditRepository, tenantID leadcredit.TenantID, op leadcredit.MembershipID) {
	t.Helper()
	err := tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		c, err := leadcredit.NewForTenant(tenantID, nowUTC())
		if err != nil {
			return err
		}
		if err := c.Topup(100, "seed", op, nowUTC()); err != nil {
			return err
		}
		return repo.Add(ctx, c)
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
}

// balanceOf reads the tenant's stored balance.
func balanceOf(t *testing.T, tx *pg.Transactor, repo *adapters.LeadCreditRepository, tenantID leadcredit.TenantID) int64 {
	t.Helper()
	var got int64
	err := tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		c, err := repo.GetByTenant(ctx, tenantID)
		if err != nil {
			return err
		}
		got = c.Balance()
		return nil
	})
	if err != nil {
		t.Fatalf("read balance: %v", err)
	}
	return got
}

// TestLeadCreditRepository_UpdateByID_ConflictOnStaleVersion proves a competing write
// committed between the load and the write yields ErrConflict (the version WHERE clause
// matching 0 rows; ADR 0059) and writes nothing.
func TestLeadCreditRepository_UpdateByID_ConflictOnStaleVersion(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewLeadCreditRepository(pool, tx)
	tenantID := leadcredit.TenantID(uuid.New().String())
	op := leadcredit.MembershipID(ids.NewV7().String())
	seedCredit(t, tx, repo, tenantID, op)

	err := tx.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		return repo.UpdateByID(ctx, tenantID, func(l *leadcredit.LeadCredit) (bool, error) {
			// A competing writer commits in its own transaction after this load.
			if err := tx.WithinTx(t.Context(), pg.TxScopePlatform, func(other context.Context) error {
				return repo.UpdateByID(other, tenantID, func(c *leadcredit.LeadCredit) (bool, error) {
					return true, c.Topup(20, "competing", op, nowUTC())
				})
			}); err != nil {
				return false, err
			}
			return true, l.Topup(50, "stale write", op, nowUTC())
		})
	})
	if !errors.Is(err, leadcredit.ErrConflict) {
		t.Fatalf("stale write: got %v, want ErrConflict", err)
	}
	if got := balanceOf(t, tx, repo, tenantID); got != 120 {
		t.Fatalf("balance = %d, want 120 (the competing write only)", got)
	}
}

// TestLeadCreditRepository_UpdateByID_CommitFlagAndNotFound: (false, nil) writes nothing,
// (true, nil) writes, and a tenant with no row is ErrNotFound.
func TestLeadCreditRepository_UpdateByID_CommitFlagAndNotFound(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewLeadCreditRepository(pool, tx)
	tenantID := leadcredit.TenantID(uuid.New().String())
	op := leadcredit.MembershipID(ids.NewV7().String())

	err := tx.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		return repo.UpdateByID(ctx, tenantID, func(*leadcredit.LeadCredit) (bool, error) { return true, nil })
	})
	if !errors.Is(err, leadcredit.ErrNotFound) {
		t.Fatalf("no row: got %v, want ErrNotFound", err)
	}

	seedCredit(t, tx, repo, tenantID, op)
	for _, commit := range []bool{false, true} {
		err := tx.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
			return repo.UpdateByID(ctx, tenantID, func(l *leadcredit.LeadCredit) (bool, error) {
				return commit, l.Topup(5, "commit flag", op, nowUTC())
			})
		})
		if err != nil {
			t.Fatalf("update (commit=%v): %v", commit, err)
		}
	}
	if got := balanceOf(t, tx, repo, tenantID); got != 105 {
		t.Fatalf("balance = %d, want 105 (only the committed top-up)", got)
	}
}

// TestLeadCreditRepository_Add_ConflictWhenTheRowExists: a second Add for the tenant is
// ErrConflict, writes nothing, and leaves the transaction usable (the handler re-reads in it).
func TestLeadCreditRepository_Add_ConflictWhenTheRowExists(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewLeadCreditRepository(pool, tx)
	tenantID := leadcredit.TenantID(uuid.New().String())
	op := leadcredit.MembershipID(ids.NewV7().String())
	seedCredit(t, tx, repo, tenantID, op)

	err := tx.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		c, err := leadcredit.NewForTenant(tenantID, nowUTC())
		if err != nil {
			return err
		}
		if err := c.Topup(7, "second add", op, nowUTC()); err != nil {
			return err
		}
		if err := repo.Add(ctx, c); !errors.Is(err, leadcredit.ErrConflict) {
			t.Errorf("second Add: got %v, want ErrConflict", err)
		}
		_, err = repo.GetByTenant(ctx, tenantID) // the tx still answers
		return err
	})
	if err != nil {
		t.Fatalf("tx after the conflict: %v", err)
	}
	if got := balanceOf(t, tx, repo, tenantID); got != 100 {
		t.Fatalf("balance = %d, want 100 (the second Add wrote nothing)", got)
	}
}

// TestLeadCreditRepository_Add_DrainsAdjustedEventToOutbox
// confirms the AdjustedEvent maps to LeadCreditAdjustedV1 on the outbox with
// tenant_id set (TenantScoped, real tenant FK; C3).
func TestLeadCreditRepository_Add_DrainsAdjustedEventToOutbox(t *testing.T) {
	// arch-test:no-parallel — cross-tenant scan; uses TruncateAll
	sharedPG.TruncateAll(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_ = ctx // arch-test:integration-timeout-anchor
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewLeadCreditRepository(pool, tx)

	tenantID := leadcredit.TenantID(uuid.New().String())
	op := leadcredit.MembershipID(ids.NewV7().String())

	fix := newPlatformOutboxFixture(t)

	err := tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		c, err := leadcredit.NewForTenant(tenantID, nowUTC())
		if err != nil {
			return err
		}
		if err := c.Topup(100, "seed", op, nowUTC()); err != nil {
			return err
		}
		return repo.Add(ctx, c)
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	msgs := fix.forwardAndWait(t, 1)
	got := platformEventTypes(msgs)
	if len(got) != 1 || got[0] != "platform.lead_credit_adjusted.v1" {
		t.Fatalf("event_types: got %v want [platform.lead_credit_adjusted.v1]", got)
	}
	// TenantScoped: must carry the real tenant FK on the wire.
	if tid := msgs[0].Metadata.Get(messaging.HeaderTenantID); tid != tenantID.String() {
		t.Errorf("tenant_id header: got %q want %q (TenantScoped — must carry real tenant FK)",
			tid, tenantID.String())
	}
}
