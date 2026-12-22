//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): the version-guarded upsert and the read of
// purchase.policy_replica against real Postgres under RLS (GOR-I4: Purchase's own replica).
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:no-synctest — the deadlock guard waits on a real pgx pool against a real
// Postgres; virtual time cannot model a connection wait.
//
// arch-test:parallel-safe — every test mints a FRESH tenant_id and the table is
// RLS-scoped, so tests are isolated by tenant.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

func tolerancesAt(overReceiptBps int) commercepolicy.Policy {
	p := commercepolicy.Default()
	p.Purchase.OverReceiptBps = overReceiptBps
	return p
}

func TestPolicyReplica_NoRowReadsTheDefaults(t *testing.T) {
	t.Parallel()
	p := purchasePool(t)
	repo := adapters.NewPolicyReplicaRepository(p, pg.NewTransactor(p))
	tid := tenant.ID(ids.NewV7().String())
	got, err := repo.ReadPolicy(t.Context(), tid)
	require.NoError(t, err)
	require.Equal(t, commercepolicy.Initial(), got)
	tol, err := repo.PurchaseTolerances(t.Context(), tid)
	require.NoError(t, err)
	def := commercepolicy.Default().Purchase
	require.Equal(t, command.Tolerances{OverReceiptBps: def.OverReceiptBps, RateToleranceBps: def.RateToleranceBps,
		InvoiceTotalTolerancePaise: def.InvoiceTotalTolerancePaise}, tol)
}

func TestPolicyReplica_StoresOnlyNewerVersionsAndAnswersTheTolerances(t *testing.T) {
	t.Parallel()
	p := purchasePool(t)
	repo := adapters.NewPolicyReplicaRepository(p, pg.NewTransactor(p))
	tid := tenant.ID(ids.NewV7().String())
	store := func(version int64, bps int) bool {
		t.Helper()
		ok, err := repo.StoreIfNewer(t.Context(), tid, commercepolicy.Versioned{Version: version, Policy: tolerancesAt(bps)})
		require.NoError(t, err)
		return ok
	}
	require.True(t, store(2, 300))
	require.False(t, store(2, 900), "a replay stores nothing")
	require.False(t, store(1, 700), "an older version stores nothing")
	tol, err := repo.PurchaseTolerances(t.Context(), tid)
	require.NoError(t, err)
	require.Equal(t, 300, tol.OverReceiptBps)
	require.True(t, store(5, 600))
	tol, err = repo.PurchaseTolerances(t.Context(), tid)
	require.NoError(t, err)
	require.Equal(t, 600, tol.OverReceiptBps)
}

func TestPolicyReplica_RowLevelSecurityIsolatesTenants(t *testing.T) {
	t.Parallel()
	p := purchasePool(t)
	tx := pg.NewTransactor(p)
	repo := adapters.NewPolicyReplicaRepository(p, tx)
	a, b := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	_, err := repo.StoreIfNewer(t.Context(), a, commercepolicy.Versioned{Version: 1, Policy: tolerancesAt(400)})
	require.NoError(t, err)
	got, err := repo.ReadPolicy(t.Context(), b)
	require.NoError(t, err)
	require.Equal(t, int64(0), got.Version, "tenant B does not read tenant A's replica")
	err = tx.WithinTenantTx(t.Context(), b.String(), func(ctx context.Context) error {
		_, serr := repo.StoreIfNewer(ctx, a, commercepolicy.Versioned{Version: 9, Policy: tolerancesAt(1)})
		return serr
	})
	require.Error(t, err, "tenant B wrote tenant A's replica row")
	got, err = repo.ReadPolicy(t.Context(), a)
	require.NoError(t, err)
	require.Equal(t, int64(1), got.Version)
}

// The tolerances are read THROUGH the receipt's or bill's transaction: with a pool of ONE connection a
// second pooled connection would deadlock, and the read sees the caller's uncommitted write.
func TestPolicyReplica_ReadsInsideTheCallersTransactionWithoutASecondConnection(t *testing.T) {
	t.Parallel()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	require.NoError(t, err)
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(one.Close)
	tx := pg.NewTransactor(one)
	repo := adapters.NewPolicyReplicaRepository(one, tx)
	tid := tenant.ID(ids.NewV7().String())
	done := make(chan error, 1)
	go func() {
		done <- tx.WithinTenantTx(t.Context(), tid.String(), func(ctx context.Context) error {
			if _, err := repo.StoreIfNewer(ctx, tid, commercepolicy.Versioned{Version: 3, Policy: tolerancesAt(800)}); err != nil {
				return err
			}
			tol, err := repo.PurchaseTolerances(ctx, tid)
			if err != nil {
				return err
			}
			if tol.OverReceiptBps != 800 {
				t.Errorf("the read did not see the caller's transaction: %+v", tol)
			}
			return nil
		})
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("PurchaseTolerances took a second pooled connection while the caller held the only one (deadlock)")
	}
}
