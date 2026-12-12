//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): a goods receipt that faults after its first line was
// written commits nothing (batches, movements, the ledger row, the reply), against real Postgres under RLS.
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:parallel-safe — every test mints a FRESH tenant and the tables are RLS-scoped, so tests
// are isolated by tenant.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// takenOnSecondLot is another path's batch that wins the race for LOT-2: Add of it conflicts, as the
// unique index (tenant, product, batch number) would.
type takenOnSecondLot struct{ batch.Repository }

func (r takenOnSecondLot) Add(ctx context.Context, b *batch.Batch) error {
	if b.BatchNumber() == "LOT-2" {
		return batch.ErrBatchNumberTaken
	}
	return r.Repository.Add(ctx, b)
}

type countingOutbox struct{ n int }

func (o *countingOutbox) EnqueueInTx(context.Context, ...integrationevents.Event) error {
	o.n++
	return nil
}

func TestReceiveGoodsReceipt_AFaultAfterTheFirstLineCommitsNothing(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	tx := pg.NewTransactor(pool)
	products := adapters.NewProductRepository(pool, tx)
	batches := adapters.NewBatchRepository(pool, tx)
	movements := adapters.NewStockMovementRepository(pool, tx)
	requests := adapters.NewStockRequestRepository(pool, tx)
	actor := membership.ID(ids.NewV7().String())
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

	p, err := product.New(product.ID(ids.NewV7().String()), tid, actor,
		product.Spec{SKU: "FAULT-1", Name: "Fault", DosageForm: "Tablet", PackSize: "10", HSNCode: "3004", GSTRateBps: 500}, now)
	require.NoError(t, err)
	require.NoError(t, products.Add(t.Context(), p))

	line := func(no int, number string) command.ReceiptStockLine {
		return command.ReceiptStockLine{
			LineNo: no, ProductID: p.ID(), BatchNumber: number,
			ManufactureDate: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), ExpiryDate: time.Date(2028, 6, 30, 0, 0, 0, 0, time.UTC),
			ManufacturerName: "Sun Remedies", ManufacturingLicenceNumber: "ML-77", MRPPaise: 12000, LandedRatePaise: 4000, Quantity: 10,
		}
	}
	outbox := &countingOutbox{}
	h := command.NewReceiveGoodsReceiptHandler(tx, requests, products, takenOnSecondLot{batches}, movements, policytest.Default(), outbox,
		func() time.Time { return now },
		func() batch.ID { return batch.ID(ids.NewV7().String()) },
		func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) })
	cmd := command.ReceiveGoodsReceiptCommand{TenantID: tid, RequestID: uuid.New(), Reference: "GRN-0001", Actor: actor,
		Lines: []command.ReceiptStockLine{line(1, "LOT-1"), line(2, "LOT-2")}}

	err = h.Handle(t.Context(), cmd)

	require.ErrorIs(t, err, batch.ErrBatchNumberTaken, "a fault is returned, so the delivery retries")
	require.Zero(t, outbox.n, "no reply")
	_, err = batches.GetByProductAndNumber(t.Context(), tid, p.ID(), "LOT-1")
	require.ErrorIs(t, err, batch.ErrNotFound, "line 1 was rolled back with the transaction")
	_, err = requests.GetByID(t.Context(), tid, stockrequest.ID(cmd.RequestID.String()))
	require.ErrorIs(t, err, stockrequest.ErrNotFound, "no ledger row: the retry decides afresh")
}
