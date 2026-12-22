//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — the packing-material lock and the cancel CHECKs on real Postgres under RLS.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

func newCarton(t *testing.T) (*adapters.MaterialRepository, *pg.Transactor, *material.Material) {
	t.Helper()
	tx := pg.NewTransactor(purchasePool(t))
	repo := adapters.NewMaterialRepository(purchasePool(t), tx)
	m, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()),
		Actor: membership.ID(ids.NewV7().String()), Details: material.Details{Name: "Carton", Unit: "nos", HSN: "4819", GSTRateBps: 1800},
		Now: time.Now().UTC()})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), m))
	return repo, tx, m
}

func addStock(m *material.Material) (bool, error) {
	return true, m.Apply(material.MovementAdjustment, 5, "count", m.CreatedBy(), ids.NewV7().String(), time.Now().UTC())
}

func TestMaterialRepository_WriteWithoutTheLockIsRefused(t *testing.T) {
	t.Parallel()
	repo, _, m := newCarton(t)
	err := repo.UpdateByID(t.Context(), m.TenantID(), m.ID(), addStock)
	require.ErrorIs(t, err, material.ErrMaterialLockNotHeld)
	got, err := repo.GetByID(t.Context(), m.TenantID(), m.ID())
	require.NoError(t, err)
	require.Zero(t, got.OnHand())
}

// A second stock write of the company queues on the lock, then applies on top of the first.
func TestMaterialLock_SecondWriterQueues(t *testing.T) {
	t.Parallel()
	repo, tx, m := newCarton(t)
	lock := adapters.NewMaterialLock(purchasePool(t))
	write := func(ctx context.Context) error {
		if err := lock.LockMaterials(ctx, m.TenantID()); err != nil {
			return err
		}
		return repo.UpdateByID(ctx, m.TenantID(), m.ID(), addStock)
	}

	holder, release := make(chan uint32, 1), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- holdingUoW{tx: tx, holder: holder, release: release}.WithinTenantTx(t.Context(), m.TenantID().String(), write)
	}()
	var pid uint32
	select {
	case pid = <-holder:
	case err := <-first:
		t.Fatalf("the first writer ended before holding the lock: %v", err)
	}
	proceeded, second := make(chan struct{}), make(chan error, 1)
	go func() {
		err := tx.WithinTenantTx(t.Context(), m.TenantID().String(), write)
		close(proceeded)
		second <- err
	}()
	queued := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%purchase.materials:%", pid, proceeded)
	close(release)
	errFirst, errSecond := <-first, <-second

	require.NoError(t, queued, "the second stock write of the company must queue on its material lock")
	require.NoError(t, errFirst)
	require.NoError(t, errSecond)
	got, err := repo.GetByID(t.Context(), m.TenantID(), m.ID())
	require.NoError(t, err)
	require.Equal(t, int64(10), got.OnHand())
}

// The database refuses a cancelled receipt without its time and a cancelling one without its attempt.
func TestMigration_GoodsReceiptCancelChecks(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	repo := adapters.NewGoodsReceiptRepository(purchasePool(t), b.tx)
	g := b.received(repo, 1, "DC-CHK")
	for name, set := range map[string]string{
		"chk_purchase_grn_cancelled_at_follows_status": "status = 'cancelled'",
		"chk_purchase_grn_cancelling_has_attempt":      "status = 'cancelling'",
	} {
		err := b.tx.WithinTenantTx(t.Context(), b.tid.String(), func(ctx context.Context) error {
			tx, ok := pg.TxFromContext(ctx)
			require.True(t, ok)
			_, err := tx.Exec(ctx, "UPDATE purchase.goods_receipts SET "+set+" WHERE id = $1", g.ID().String())
			return err
		})
		require.ErrorContains(t, err, name)
	}
}
