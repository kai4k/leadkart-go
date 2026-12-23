//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a handful of short
// tenant-scoped statements on a fresh tenant.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// The catalogue import's SKU read sees every product of the company, active or not (SKUs never free
// up), and only the company's.
func TestProductRepository_ListIDsBySKU(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	active := rig.importedProduct(t, product.ImportSpec{Active: true})
	inactive := rig.importedProduct(t, product.ImportSpec{Active: false})
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{active, inactive}))
	other := newStockRig(t)
	foreign := other.importedProduct(t, product.ImportSpec{Active: true})
	require.NoError(t, other.products.AddMany(other.ctx, other.tid, []*product.Product{foreign}))

	got, err := rig.products.ListIDsBySKU(rig.ctx, rig.tid, []string{active.SKU(), inactive.SKU(), foreign.SKU(), "NOBODY"})
	require.NoError(t, err)
	require.Equal(t, map[string]product.ID{active.SKU(): active.ID(), inactive.SKU(): inactive.ID()}, got)
}

// An imported batch is inserted holding its opening stock, in the one statement of its chunk; its
// opening movement goes in with the chunk's other movements, by a member or by LeadKart staff; the
// batch-number read finds it under its product only.
func TestImportedStock_BatchesAndOpeningMovementsLandInOneStatementEach(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pool := repoFixture(t)
	movements := adapters.NewStockMovementRepository(pool, pg.NewTransactor(pool))
	pid, otherPID := rig.product(t, product.Spec{DosageForm: "Tablet"}), rig.product(t, product.Spec{DosageForm: "Tablet"})
	expiry := time.Date(2099, 3, 31, 0, 0, 0, 0, time.UTC)
	operator := uuid.New()
	importRef := "import:" + uuid.NewString()
	build := func(number string, stock int64, byStaff bool) (*batch.Batch, *stockmovement.Movement) {
		t.Helper()
		actor, op, ref := rig.actor, uuid.Nil, &importRef
		if byStaff {
			actor, op, ref = "", operator, nil
		}
		b, err := batch.NewImported(batch.ID(ids.NewV7().String()), pid, rig.tid, actor, op, testOrigin(), batch.ImportSpec{BatchNumber: number, ExpiryDate: expiry}, fixedNow)
		require.NoError(t, err)
		require.NoError(t, b.ApplyMovement(batch.MovementInbound, stock, fixedNow, fixedNow))
		m, err := stockmovement.NewImported(stockmovement.ID(ids.NewV7().String()), stockmovement.Spec{
			BatchID: b.ID(), ProductID: pid, TenantID: rig.tid, Type: batch.MovementInbound, Quantity: stock,
			QuantityOnHandAfter: b.QuantityOnHand(), Reason: "Opening stock", ActorMembershipID: actor, SourceReference: ref,
		}, op, fixedNow)
		require.NoError(t, err)
		return b, m
	}
	b1, m1 := build("NB1", 10, false)
	b2, m2 := build("NB2", 4, true)
	require.NoError(t, rig.batches.AddMany(rig.ctx, rig.tid, []*batch.Batch{b1, b2}))
	require.NoError(t, movements.AddMany(rig.ctx, rig.tid, []*stockmovement.Movement{m1, m2}))

	got, err := rig.batches.GetByID(rig.ctx, rig.tid, b1.ID())
	require.NoError(t, err)
	require.Equal(t, int64(10), got.QuantityOnHand())
	require.Equal(t, b1.Version(), got.Version(), "the stored version is the aggregate's")

	byMember, err := movements.GetByID(rig.ctx, rig.tid, m1.ID())
	require.NoError(t, err)
	require.Equal(t, rig.actor, byMember.ActorMembershipID())
	require.Equal(t, uuid.Nil, byMember.OperatorPersonID())
	require.Equal(t, int64(10), byMember.QuantityOnHandAfter())
	require.NotNil(t, byMember.SourceReference(), "the movement names the import that posted it")
	require.Equal(t, importRef, *byMember.SourceReference())
	byStaff, err := movements.GetByID(rig.ctx, rig.tid, m2.ID())
	require.NoError(t, err)
	require.True(t, byStaff.ActorMembershipID().IsZero())
	require.Equal(t, operator, byStaff.OperatorPersonID())
	require.Nil(t, byStaff.SourceReference(), "no reference travels NULL")

	held, err := rig.batches.ListIDsByNumber(rig.ctx, rig.tid, []batch.NumberKey{
		{ProductID: pid, BatchNumber: "NB1"}, {ProductID: otherPID, BatchNumber: "NB2"}, {ProductID: pid, BatchNumber: "NB9"},
	})
	require.NoError(t, err)
	require.Equal(t, map[batch.NumberKey]batch.ID{{ProductID: pid, BatchNumber: "NB1"}: b1.ID()}, held)

	// A movement that is not an opening inbound never rides the import statement.
	out, err := stockmovement.New(stockmovement.ID(ids.NewV7().String()), stockmovement.Spec{
		BatchID: b1.ID(), ProductID: pid, TenantID: rig.tid, Type: batch.MovementOutbound, Quantity: -1,
		QuantityOnHandAfter: 9, Reason: "Sold", ActorMembershipID: rig.actor,
	}, fixedNow)
	require.NoError(t, err)
	out.PullEvents()
	require.Error(t, movements.AddMany(rig.ctx, rig.tid, []*stockmovement.Movement{out}))
}
