//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

type companyIn29 struct{}

func (companyIn29) CompanyGST(_ context.Context, tid tenancy.ID) (company.GST, error) {
	return company.GST{ID: tid.String(), Name: "Medisun Pharma", StateCode: "29"}, nil
}

type quarantineAll struct{}

func (quarantineAll) RebatchedFrom(context.Context, tenancy.ID, string) ([]string, error) {
	return nil, nil
}

func (quarantineAll) Quarantined(context.Context, tenancy.ID, string) (int64, error) {
	return 1_000, nil
}

// A supplier row with neither a GSTIN nor a State lands incomplete through the real import (dry run ==
// commit), keeps ” as its state, is found by ?missing=state, and no bill, debit note or job-work
// challan is made against it until the edit sets the state.
//
// SQL-contract: suppliers_state_code_check and chk_suppliers_state_with_gstin, InsertSuppliers, the
// ListSuppliersPage state filter, UpdateSupplier.
func TestSupplierWithoutAState_LandsAndCannotPurchaseUntilSet(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewSupplierRepository(pool, tx)
	ctx := t.Context()
	tid := tenancy.ID(ids.NewV7().String())
	member := memberid.ID(uuid.NewString())
	h := command.NewImportSuppliersHandler(tx, repo, heldRows{}, &eventSpy{}, func() time.Time { return supplierImportedAt },
		func() supplier.ID { return supplier.ID(ids.NewV7().String()) }, uuid.New)
	run := func(dryRun bool) bulkimport.LandingResult {
		t.Helper()
		res, err := h.Handle(ctx, command.ImportSuppliersCommand{TenantID: tid, Actor: bulkimport.Actor{MembershipID: uuid.MustParse(string(member))},
			CommandID: uuid.New(), Request: bulkimport.LandingRequest[command.ImportSupplierRow]{ImportID: uuid.New(), DryRun: dryRun,
				Rows: []command.ImportSupplierRow{{Key: "S-QUIET", Name: "Quiet Cartons", Kind: "Packing"}}}})
		require.NoError(t, err)
		return res
	}
	dry := run(true)
	res := run(false)
	require.Equal(t, bulkimport.StateIncomplete, res.Rows[0].State)
	require.Equal(t, dry.Rows[0].State, res.Rows[0].State)
	require.Equal(t, dry.Rows[0].MissingFields, res.Rows[0].MissingFields, "a dry run answers as the commit")
	require.Equal(t, []string{supplier.FieldState}, completeness.Fields(res.Rows[0].MissingFields))
	sid := supplier.ID(res.Rows[0].ID)

	got, err := repo.GetByID(ctx, tid, sid)
	require.NoError(t, err)
	require.Empty(t, got.Details().StateCode)
	// A GSTIN carries its state: the database refuses a GSTIN beside an empty state (review M-5).
	require.ErrorContains(t, execAsTenant(t, pool, tid, func(q *ownerseed.Queries) error {
		return q.SetGstinOfSupplier(ctx, ownerseed.SetGstinOfSupplierParams{Gstin: "27AAPFU0939F1ZV", ID: string(sid)})
	}),
		"chk_suppliers_state_with_gstin")
	page, err := adapters.SupplierReader{Reader: adapters.NewReader(pool, tx)}.ListPage(ctx, tid, query.SupplierFilter{Missing: supplier.FieldState}, query.Page{PageSize: 50})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, sid.String(), page.Items[0].ID)

	requireGap := func(err error) {
		t.Helper()
		gap, ok := errors.AsType[*completeness.MissingError](err)
		require.True(t, ok, "err = %v", err)
		require.Equal(t, completeness.MissingError{Kind: completeness.KindSupplier, RecordID: sid.String(), RecordName: "Quiet Cartons",
			Field: supplier.FieldState, Action: completeness.ActionPurchasing}, *gap)
	}
	now := func() time.Time { return supplierImportedAt }
	numbers := adapters.NewDocumentNumberAllocator(pool)
	bills, receipts := adapters.NewBillRepository(pool, tx), adapters.NewGoodsReceiptRepository(pool, tx)
	_, err = command.NewPostBillHandler(tx, adapters.NewSupplierMoneyLock(pool), bills, adapters.NewOpeningPayableRepository(pool, tx), adapters.NewDebitNoteRepository(pool, tx), receipts, adapters.NewPurchaseOrderRepository(pool, tx), repo, companyIn29{}, numbers,
		adapters.NewPolicyReplicaRepository(pool, tx), now, func() bill.ID { return bill.ID(ids.NewV7().String()) }).
		Handle(ctx, command.PostBillCommand{TenantID: tid, Actor: member, SupplierID: sid.String(), InvoiceNo: "QC-1", BillDate: supplierImportedAt,
			InvoiceTotalPaise: 100, Lines: []command.BillLine{{GRNID: uuid.NewString(), GRNLineNo: 1, Qty: 1}}})
	requireGap(err)
	_, err = command.NewIssueDebitNoteHandler(tx, adapters.NewSupplierMoneyLock(pool), adapters.NewDebitNoteRepository(pool, tx), bills, receipts, repo, companyIn29{}, quarantineAll{}, numbers, noSeller{}, now,
		func() debitnote.ID { return debitnote.ID(ids.NewV7().String()) }).
		Handle(ctx, command.IssueDebitNoteCommand{TenantID: tid, Actor: member, SupplierID: sid.String(), Reason: debitnote.ReasonDamaged,
			Lines: []command.DebitNoteLine{{BatchID: uuid.NewString(), Qty: 1}}})
	requireGap(err)
	_, err = command.NewSendJobWorkHandler(tx, adapters.NewMaterialLock(pool), adapters.NewJobWorkRepository(pool, tx), adapters.NewMaterialRepository(pool, tx), repo, numbers, noSeller{}, now,
		func() jobwork.ID { return jobwork.ID(ids.NewV7().String()) }, func() string { return ids.NewV7().String() }).
		Handle(ctx, command.SendJobWorkCommand{TenantID: tid, Actor: member, JobWorkerID: sid.String(), ChallanDate: supplierImportedAt,
			Lines: []command.JobWorkLine{{MaterialID: uuid.NewString(), QtySent: 1}}})
	requireGap(err)

	// The edit sets the state; the supplier is then complete and may be billed.
	d := got.Details()
	d.StateCode = "27"
	_, err = command.NewChangeSupplierHandler(repo, now).Handle(ctx, command.ChangeSupplierCommand{TenantID: tid, SupplierID: sid,
		Change: command.SupplierUpdate,
		Edit:   func(supplier.Details) supplier.Details { return d }})
	require.NoError(t, err)
	set, err := repo.GetByID(ctx, tid, sid)
	require.NoError(t, err)
	require.Equal(t, "27", set.Details().StateCode)
	require.Empty(t, set.MissingFields())
	require.NoError(t, set.RequireStateToPurchase())
}

// execAsTenant runs one query as the application role inside tid's tenant scope, rolled back.
func execAsTenant(t *testing.T, pool *pgxpool.Pool, tid tenancy.ID, run func(*ownerseed.Queries) error) error {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tid.String()))
	return run(ownerseed.New(tx))
}
