//go:build integration

// arch-test:sql-contract — a receipt and a goods return settle on a one-connection pool (ADR 0086).

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

type noSeller struct{}

func (noSeller) Seller(context.Context, tenancy.ID, time.Time) (company.Seller, error) {
	return company.Seller{}, nil
}

type registeredIn29 struct{}

func (registeredIn29) CompanyGST(_ context.Context, tid tenancy.ID) (company.GST, error) {
	return company.GST{ID: tid.String(), Name: "Medisun Pharma", StateCode: "29"}, nil
}

// pooledQuarantine takes a connection of its own, as Inventory's read does: asked inside the transaction, it waits forever.
type pooledQuarantine struct{ pool *pgxpool.Pool }

func (q pooledQuarantine) Quarantined(ctx context.Context, _ tenancy.ID, _ string) (int64, error) {
	c, err := q.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	c.Release()
	return 1_000, nil
}

func (pooledQuarantine) RebatchedFrom(context.Context, tenancy.ID, string) ([]string, error) {
	return nil, nil
}

// Each settle step opens one transaction and takes no second connection: on a pool of one it would wait out the deadline.
func TestPurchaseSettle_GoodsReceiptAndDebitNoteOnAOneConnectionPool(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	sup := b.namedSupplier("One Conn Traders")

	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	require.NoError(t, err)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	tx := pg.NewTransactor(pool)
	receipts, bills := adapters.NewGoodsReceiptRepository(pool, tx), adapters.NewBillRepository(pool, tx)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	newID := func() string { return ids.NewV7().String() }

	failed := b.receipt(sup, 1, "INV-F", listDay(2), true)
	require.NoError(t, command.NewFailReceiptHandler(tx, receipts, adapters.NewPurchaseOrderRepository(pool, tx), creditNow).
		Handle(ctx, command.FailReceiptCommand{TenantID: b.tid, ReceiptID: failed.ID(), Failure: goodsreceipt.Failure{Code: goodsreceipt.FailureBatchExpired, LineNo: 1}}))

	got := b.receipt(sup, 2, "INV-C", listDay(2), true)
	batch := newID()
	require.NoError(t, command.NewConfirmReceiptHandler(tx, adapters.NewMaterialLock(pool), receipts, adapters.NewMaterialRepository(pool, tx), creditNow, newID).
		Handle(ctx, command.ConfirmReceiptCommand{TenantID: b.tid, ReceiptID: got.ID(), Batches: []goodsreceipt.BatchOfLine{{LineNo: 1, BatchID: batch}}}))

	item := got.Lines()[0].ItemID
	bl, err := bill.New(bill.NewInput{ID: bill.ID(newID()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor, SupplierID: sup.String(), InvoiceNo: "INV/1C",
		BillDate: listDay(3), InvoiceTotalPaise: 100,
		Terms: bill.Terms{SupplierState: "29", CompanyState: "29", PaymentTermsDays: 30, InvoiceTotalTolerancePaise: 100},
		Lines: []bill.LineInput{{GRNID: got.ID().String(), GRNLineNo: 1, Kind: "product", ItemID: item, Qty: 1, RatePaise: 100, ReferenceRatePaise: 100}},
		Now:   creditNow()})
	require.NoError(t, err)
	require.NoError(t, bills.Add(ctx, bl))

	note, err := command.NewIssueDebitNoteHandler(tx, adapters.NewSupplierMoneyLock(pool), adapters.NewDebitNoteRepository(pool, tx), bills, receipts,
		adapters.NewSupplierRepository(pool, tx), registeredIn29{}, pooledQuarantine{pool}, adapters.NewDocumentNumberAllocator(pool), noSeller{}, creditNow,
		func() debitnote.ID { return debitnote.ID(newID()) }).
		Handle(ctx, command.IssueDebitNoteCommand{TenantID: b.tid, Actor: b.actor, SupplierID: sup.String(), BillID: bl.ID().String(), Reason: debitnote.ReasonDamaged,
			Lines: []command.DebitNoteLine{{ProductID: item, BatchID: batch, Qty: 1}}})
	require.NoError(t, err)
	require.Equal(t, debitnote.StatusPending, note.Status)
}
