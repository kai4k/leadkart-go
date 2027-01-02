//go:build integration

// arch-test:no-timeout-needed — same rationale as money_lock_integration_test.go: go test's -timeout plus t.Context().
package adapters_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

// A cancelled receipt and a cancelled challan are kept with who, when and why, and count nowhere.
func TestJobworkCancel_IsStoredAndCountsInNoBalanceOrReturn(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	now := creditNow()
	c := b.challan(b.supplier, 1, listDay(1))
	repo := adapters.NewJobWorkRepository(purchasePool(t), b.tx)
	change := func(mutate func(*jobwork.Challan) error) {
		t.Helper()
		require.NoError(t, repo.UpdateByID(t.Context(), b.tid, c.ID(), func(c *jobwork.Challan) (bool, error) { return true, mutate(c) }))
	}
	change(func(c *jobwork.Challan) error {
		return c.ReceiveBack(jobwork.ReceiptInput{ChallanRef: "JW-1", FGDescription: "cartons", NatureOfJobWork: "printing",
			ReceivedOn: listDay(2), ChallanDate: listDay(2), Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 10}}}, creditNow())
	})
	change(func(c *jobwork.Challan) error { return c.CancelReceipt(1, "wrong challan", b.actor, creditNow()) })

	reader := adapters.JobWorkReader{Reader: b.reader}
	rows, err := reader.Balances(t.Context(), b.tid, "", 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.EqualValues(t, 10, rows[0].Balance)
	back, err := reader.Itc04(t.Context(), b.tid, listDay(1), listDay(3), 10)
	require.NoError(t, err)
	assert.Len(t, back.Sent, 1)
	assert.Empty(t, back.Received)

	change(func(c *jobwork.Challan) error { return c.Cancel("never sent", b.actor, now) })

	got, err := repo.GetByID(t.Context(), b.tid, c.ID())
	require.NoError(t, err)
	assert.Equal(t, jobwork.StateCancelled, got.State())
	assert.Equal(t, "never sent", got.Cancellation().Reason)
	assert.Equal(t, b.actor, got.Cancellation().By)
	assert.True(t, now.Equal(got.Cancellation().At))
	require.Len(t, got.Receipts(), 1)
	assert.Equal(t, "wrong challan", got.Receipts()[0].CancelReason)
	rows, err = reader.Balances(t.Context(), b.tid, "", 10)
	require.NoError(t, err)
	assert.Empty(t, rows)
	back, err = reader.Itc04(t.Context(), b.tid, listDay(1), listDay(3), 10)
	require.NoError(t, err)
	assert.Empty(t, back.Sent)
}

// The material ledger takes the two movements that undo job work.
func TestMaterialRepository_StoresTheJobWorkUndoMovements(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	repo := adapters.NewMaterialRepository(purchasePool(t), pg.NewTransactor(purchasePool(t)))
	m, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: b.tid, Actor: b.actor,
		Details: material.Details{Name: "Foil", Unit: "nos", HSN: "7310", GSTRateBps: 1800}, Now: creditNow()})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), m))
	lock := adapters.NewMaterialLock(purchasePool(t))
	require.NoError(t, pg.NewTransactor(purchasePool(t)).WithinTenantTx(t.Context(), b.tid, func(ctx context.Context) error {
		if err := lock.LockMaterials(ctx, b.tid); err != nil {
			return err
		}
		return repo.UpdateByID(ctx, b.tid, m.ID(), func(m *material.Material) (bool, error) {
			if err := m.UndoJobWorkOut(5, "JW-1", b.actor, ids.NewV7().String(), creditNow()); err != nil {
				return false, err
			}
			return true, m.UndoJobWorkIn(2, "JW-1", b.actor, ids.NewV7().String(), creditNow())
		})
	}))
}
