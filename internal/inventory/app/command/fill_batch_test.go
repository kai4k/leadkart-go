package command_test

import (
	"errors"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func ptrTo[T any](v T) *T { return &v }

// The product PATCH fills a missing catalogue field once; a different value later is refused, the
// same value again is a no-op (fill-only, owner Ruling 19).
func TestUpdateProductHandler_FillsAMissingFieldOnce(t *testing.T) {
	t.Parallel()
	repo := newFakeProductRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p, err := product.NewImported(testNewProductID(), tid, "", uuid.New(), testOrigin(), product.ImportSpec{SKU: "IMP-1", Name: "Imported"}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), p))
	h := newUpdate(repo, commercepolicy.DrugScheduleOptional)

	fill := command.UpdateProductCommand{TenantID: tid, ProductID: p.ID(), ActorMembershipID: actor, HSNCode: ptrTo("3004"), PackSize: ptrTo("10 x 10")}
	require.NoError(t, h.Handle(t.Context(), fill))
	got, err := repo.GetByID(t.Context(), tid, p.ID())
	require.NoError(t, err)
	require.Equal(t, "3004", got.HSNCode())
	require.Equal(t, "10 x 10", got.PackSize())

	require.NoError(t, h.Handle(t.Context(), fill), "the same values again change nothing")
	err = h.Handle(t.Context(), command.UpdateProductCommand{TenantID: tid, ProductID: p.ID(), ActorMembershipID: actor, HSNCode: ptrTo("3003")})
	require.ErrorIs(t, err, completeness.ErrAlreadySet)
}

func TestFillBatchHandler_FillsTheExpiryOnceThenTheBatchMaySell(t *testing.T) {
	t.Parallel()
	products, batches := newFakeProductRepo(), newFakeBatchRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, products, tid, actor, "FILL-1")
	b, err := batch.NewImported(testNewBatchID(), p.ID(), tid, actor, uuid.Nil, testOrigin(), batch.ImportSpec{BatchNumber: "NB1"}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, batches.Add(t.Context(), b))
	h := command.NewFillBatchHandler(batches, policytest.Default(), func() time.Time { return fixedNow })
	fill := func(f batch.Fill) command.FillBatchCommand {
		return command.FillBatchCommand{TenantID: tid, ActorMembershipID: actor, BatchID: b.ID(), Fill: f}
	}

	exp := time.Date(2030, 5, 31, 0, 0, 0, 0, time.UTC)
	require.NoError(t, h.Handle(t.Context(), fill(batch.Fill{ExpiryDate: &exp})))
	got, err := batches.GetByID(t.Context(), tid, b.ID())
	require.NoError(t, err)
	require.True(t, got.HasExpiry())
	require.True(t, got.ExpiryDate().Equal(exp))

	other := time.Date(2031, 1, 31, 0, 0, 0, 0, time.UTC)
	err = h.Handle(t.Context(), fill(batch.Fill{ExpiryDate: &other}))
	require.ErrorIs(t, err, completeness.ErrAlreadySet)
	err = h.Handle(t.Context(), command.FillBatchCommand{TenantID: tid, ActorMembershipID: actor, BatchID: batch.ID(uuid.NewString()), Fill: batch.Fill{ExpiryDate: &exp}})
	require.ErrorIs(t, err, batch.ErrNotFound)
}

// A batch imported without an expiry takes stock in and may be counted down, but an outbound is
// the one missing_field problem naming the batch (preflight M11).
func TestLogStockMovementHandler_ABatchWithoutExpiryNeverLeavesAsASale(t *testing.T) {
	t.Parallel()
	products, batches, movements := newFakeProductRepo(), newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, products, tid, actor, "NOEXP-1")
	b, err := batch.NewImported(testNewBatchID(), p.ID(), tid, actor, uuid.Nil, testOrigin(), batch.ImportSpec{BatchNumber: "NB1"}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, batches.Add(t.Context(), b))
	h := command.NewLogStockMovementHandler(&fakeUoW{}, batches, movements, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)
	log := func(mt batch.MovementType, dir batch.Direction, qty int64) error {
		cmd := command.LogStockMovementCommand{
			TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: mt, Direction: dir, Quantity: qty, Reason: "count",
		}
		if mt == batch.MovementAdjustment {
			return approved(t, batches, movements, cmd)
		}
		_, err := h.Handle(t.Context(), cmd)
		return err
	}

	require.NoError(t, log(batch.MovementInbound, "", 10))
	require.NoError(t, log(batch.MovementAdjustment, batch.DirectionDown, 2), "a count correction down is allowed")
	err = log(batch.MovementOutbound, "", 1)
	gap, ok := errors.AsType[*completeness.MissingError](err)
	require.True(t, ok, "err = %v", err)
	require.Equal(t, completeness.MissingError{Kind: completeness.KindBatch, RecordID: b.ID().String(), RecordName: "NB1",
		Field: "expiry_date", Action: completeness.ActionSelling}, *gap)
}

// A fill refuses a manufacture date after the company business day, as create does: fill-only
// would make the bad date permanent.
func TestFillBatchHandler_RefusesAManufactureDateInTheFuture(t *testing.T) {
	t.Parallel()
	products, batches := newFakeProductRepo(), newFakeBatchRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, products, tid, actor, "FILL-2")
	b, err := batch.NewImported(testNewBatchID(), p.ID(), tid, actor, uuid.Nil, testOrigin(), batch.ImportSpec{BatchNumber: "NB2"}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, batches.Add(t.Context(), b))
	h := command.NewFillBatchHandler(batches, policytest.Default(), func() time.Time { return fixedNow })

	tomorrow := time.Date(fixedNow.Year(), fixedNow.Month(), fixedNow.Day()+1, 0, 0, 0, 0, time.UTC)
	err = h.Handle(t.Context(), command.FillBatchCommand{TenantID: tid, ActorMembershipID: actor, BatchID: b.ID(), Fill: batch.Fill{ManufactureDate: &tomorrow}})
	require.ErrorIs(t, err, batch.ErrManufactureDateInFuture)
	got, err := batches.GetByID(t.Context(), tid, b.ID())
	require.NoError(t, err)
	require.True(t, got.ManufactureDate().IsZero(), "a refused fill changes nothing")

	today := time.Date(fixedNow.Year(), fixedNow.Month(), fixedNow.Day(), 0, 0, 0, 0, time.UTC)
	require.NoError(t, h.Handle(t.Context(), command.FillBatchCommand{TenantID: tid, ActorMembershipID: actor, BatchID: b.ID(), Fill: batch.Fill{ManufactureDate: &today}}))
}
