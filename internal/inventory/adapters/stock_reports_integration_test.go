//go:build integration

// arch-test:no-timeout-needed — a handful of local Postgres round trips.
// arch-test:no-synctest — real database I/O.
package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// PBI-35: the stock reports tie to the ledger — closing equals the quantity on hand.
func TestStockReports_ClosingTiesToQuantityOnHand(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pool := repoFixture(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	id := rig.batch(t, pid, monthEnd(2027, time.June), 0, 0, 0)
	log := rig.logger(pool)
	for _, m := range []struct {
		typ batch.MovementType
		qty int64
	}{{batch.MovementInbound, 100}, {batch.MovementOutbound, 30}, {batch.MovementQuarantine, 5}} {
		_, err := log.Handle(rig.ctx, command.LogStockMovementCommand{
			TenantID: rig.tid, BatchID: id, ActorMembershipID: rig.actor, Type: m.typ, Quantity: m.qty, Reason: "count",
		})
		require.NoError(t, err)
	}
	held, err := rig.batches.GetByID(rig.ctx, rig.tid, id)
	require.NoError(t, err)

	reports := query.NewStockReports(adapters.NewStockLedgerReader(pool, pg.NewTransactor(pool)), policytest.Default(),
		func() time.Time { return fixedNow })
	day := func(d time.Time) time.Time { return d.UTC().Truncate(24 * time.Hour) }
	q := query.StockReportQuery{TenantID: rig.tid, WithMovement: true, SeesCost: true,
		Period: reportperiod.Period{From: day(fixedNow), To: day(fixedNow)}}

	summary, err := reports.Summary(rig.ctx, q, 10)
	require.NoError(t, err)
	require.Len(t, summary, 1)
	require.Equal(t, int64(100), summary[0].In)
	require.Equal(t, int64(30), summary[0].Out)
	require.Equal(t, held.QuantityOnHand(), summary[0].Closing)
	require.Equal(t, held.QuantityOnHand()*18000, summary[0].ClosingCost.Paise)

	asOf, err := reports.AsOf(rig.ctx, q, 10)
	require.NoError(t, err)
	require.Len(t, asOf, 1)
	require.Equal(t, held.QuantityOnHand(), asOf[0].Closing)

	q.Period = reportperiod.Period{From: day(fixedNow).AddDate(0, 0, 1), To: day(fixedNow).AddDate(0, 0, 1)}
	next, err := reports.Summary(rig.ctx, q, 10)
	require.NoError(t, err)
	require.Equal(t, held.QuantityOnHand(), next[0].Opening)
	require.Equal(t, held.QuantityOnHand(), next[0].Closing)
}
