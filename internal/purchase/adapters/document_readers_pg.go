package adapters

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
)

// ----- purchase orders ---------------------------------------------------------------

// OrderReader is the [query.OrderReader] of the module.
type OrderReader struct{ *Reader }

var _ query.OrderReader = OrderReader{}

// ListPage lists purchase orders, newest first.
func (r OrderReader) ListPage(ctx context.Context, tenantID tenant.ID, states []string, supplierID string, p query.Page) (pagination.Page[query.OrderRow], error) {
	sc, err := scopeOf(supplierID, p.Search)
	if err != nil {
		return pagination.Page[query.OrderRow]{}, err
	}
	// the views (query.OrderFilter.States): every state, one state, or the awaiting pair, which has its own
	// partial indexes; one state is one value so its index walks it in page order
	var state *string
	awaiting := false
	switch {
	case len(states) == 0:
	case len(states) == 1:
		state = &states[0]
	case slices.Equal(states, []string{string(purchaseorder.StatePlaced), string(purchaseorder.StatePartReceived)}):
		awaiting = true
	default:
		return pagination.Page[query.OrderRow]{}, fmt.Errorf("purchase order list: states %v are not a view", states)
	}
	return readKeyset(ctx, r.Reader, tenantID, p, func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID) ([]query.OrderRow, error) {
		rows, qerr := orderRows(ctx, q, sc, awaiting, state, tid, at, id, limit(p))
		rows = ofSupplier(rows, sc.numberOf, func(x db.ListPurchaseOrdersPageRow) pgtype.UUID { return x.SupplierID })
		out := make([]query.OrderRow, 0, len(rows))
		for _, x := range rows {
			out = append(out, query.OrderRow{ID: idStr(x.ID), Number: x.NumberSeq, SupplierID: idStr(x.SupplierID), SupplierName: x.SupplierName,
				State: x.State, ExpectedOn: dateOrNil(x.ExpectedOn), TotalPaise: x.TotalPaise, CreatedAt: pgconv.TimeFromPg(x.CreatedAt)})
		}
		return out, qerr
	}, func(x query.OrderRow) pagination.Cursor { return pagination.Cursor{SortValue: x.CreatedAt, ID: x.ID} })
}

// orderRows reads one page of orders through the statement of its scope: the open orders have their own
// partial indexes (bounded by them, not by the history); one supplier, or the suppliers a search named, are
// walked a seek at a time (the OfSuppliers statements).
func orderRows(ctx context.Context, q *db.Queries, sc listScope, awaiting bool, state *string,
	tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID, n int32) ([]db.ListPurchaseOrdersPageRow, error) {
	switch {
	case sc.empty:
		return nil, nil
	case awaiting && sc.suppliers != nil:
		got, err := q.ListAwaitingOrdersPageOfSuppliers(ctx, db.ListAwaitingOrdersPageOfSuppliersParams{SupplierIds: sc.suppliers, TenantID: tid,
			CursorCreatedAt: at, CursorID: id, RowLimit: n})
		return convertRows(got, func(x db.ListAwaitingOrdersPageOfSuppliersRow) db.ListPurchaseOrdersPageRow {
			return db.ListPurchaseOrdersPageRow(x)
		}), err
	case awaiting:
		got, err := q.ListAwaitingOrdersPage(ctx, db.ListAwaitingOrdersPageParams{TenantID: tid, NumberSeq: sc.number,
			CursorCreatedAt: at, CursorID: id, RowLimit: n})
		return convertRows(got, func(x db.ListAwaitingOrdersPageRow) db.ListPurchaseOrdersPageRow {
			return db.ListPurchaseOrdersPageRow(x)
		}), err
	case sc.suppliers != nil:
		got, err := q.ListPurchaseOrdersPageOfSuppliers(ctx, db.ListPurchaseOrdersPageOfSuppliersParams{SupplierIds: sc.suppliers, TenantID: tid,
			State: state, CursorCreatedAt: at, CursorID: id, RowLimit: n})
		return convertRows(got, func(x db.ListPurchaseOrdersPageOfSuppliersRow) db.ListPurchaseOrdersPageRow {
			return db.ListPurchaseOrdersPageRow(x)
		}), err
	default:
		return q.ListPurchaseOrdersPage(ctx, db.ListPurchaseOrdersPageParams{TenantID: tid, State: state, NumberSeq: sc.number,
			CursorCreatedAt: at, CursorID: id, RowLimit: n})
	}
}

// ReceiptsOf lists the receipts taken against an order.
func (r OrderReader) ReceiptsOf(ctx context.Context, tenantID tenant.ID, orderID string) ([]query.LinkedDoc, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	oid, err := optUUID(orderID)
	if err != nil {
		return nil, err
	}
	var out []query.LinkedDoc
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.ListGoodsReceiptsOfOrder(ctx, db.ListGoodsReceiptsOfOrderParams{TenantID: tid, PurchaseOrderID: oid, RowLimit: 50})
		for _, x := range rows {
			out = append(out, query.LinkedDoc{Kind: "goods_receipt", ID: idStr(x.ID), Number: x.NumberSeq, Label: x.SupplierRef, Status: x.Status})
		}
		return qerr
	})
	return out, err
}

// ----- goods receipts ----------------------------------------------------------------

// ReceiptReader is the [query.ReceiptReader] of the module.
type ReceiptReader struct{ *Reader }

var _ query.ReceiptReader = ReceiptReader{}

// ListPage lists goods receipts, newest first.
func (r ReceiptReader) ListPage(ctx context.Context, tenantID tenant.ID, f query.ReceiptFilter, p query.Page) (pagination.Page[query.ReceiptRow], error) {
	sc, err := scopeOf(f.Supplier, p.Search)
	if err != nil {
		return pagination.Page[query.ReceiptRow]{}, err
	}
	return readKeyset(ctx, r.Reader, tenantID, p, func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID) ([]query.ReceiptRow, error) {
		rows, qerr := receiptRows(ctx, q, sc, f.ToBill, tid, at, id, limit(p))
		rows = ofSupplier(rows, sc.numberOf, func(x db.ListGoodsReceiptsPageRow) pgtype.UUID { return x.SupplierID })
		out := make([]query.ReceiptRow, 0, len(rows))
		for _, x := range rows {
			po := ""
			if x.PurchaseOrderID.Valid {
				po = idStr(x.PurchaseOrderID)
			}
			out = append(out, query.ReceiptRow{ID: idStr(x.ID), Number: x.NumberSeq, SupplierID: idStr(x.SupplierID), SupplierName: x.SupplierName,
				PurchaseOrderID: po, SupplierRef: x.SupplierRef, ReceivedOn: pgconv.TimeFromPgDate(x.ReceivedOn), Billing: x.Billing, CreatedAt: pgconv.TimeFromPg(x.CreatedAt),
				Status: x.Status, FailedAt: pgconv.TimeFromPg(x.FailedAt), RequestedAt: pgconv.TimeFromPg(x.RequestedAt),
				Failure: goodsreceipt.Failure{Code: goodsreceipt.FailureCode(x.FailureCode), LineNo: int(x.FailureLineNo), Field: x.FailureField, FieldCode: x.FailureFieldCode}})
		}
		return out, qerr
	}, func(x query.ReceiptRow) pagination.Cursor { return pagination.Cursor{SortValue: x.CreatedAt, ID: x.ID} })
}

// receiptRows reads one page of receipts through the statement of its scope: the receipts pending for a
// bill have their own partial indexes (bounded by them, not by the history); one supplier, or the suppliers a
// search named, are walked a seek at a time (the OfSuppliers statements).
func receiptRows(ctx context.Context, q *db.Queries, sc listScope, toBill bool,
	tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID, n int32) ([]db.ListGoodsReceiptsPageRow, error) {
	switch {
	case sc.empty:
		return nil, nil
	case toBill && sc.suppliers != nil:
		got, err := q.ListGoodsReceiptsToBillPageOfSuppliers(ctx, db.ListGoodsReceiptsToBillPageOfSuppliersParams{SupplierIds: sc.suppliers, TenantID: tid,
			CursorCreatedAt: at, CursorID: id, RowLimit: n})
		return convertRows(got, func(x db.ListGoodsReceiptsToBillPageOfSuppliersRow) db.ListGoodsReceiptsPageRow {
			return db.ListGoodsReceiptsPageRow(x)
		}), err
	case toBill:
		got, err := q.ListGoodsReceiptsToBillPage(ctx, db.ListGoodsReceiptsToBillPageParams{TenantID: tid, NumberSeq: sc.number,
			CursorCreatedAt: at, CursorID: id, RowLimit: n})
		return convertRows(got, func(x db.ListGoodsReceiptsToBillPageRow) db.ListGoodsReceiptsPageRow {
			return db.ListGoodsReceiptsPageRow(x)
		}), err
	case sc.suppliers != nil:
		got, err := q.ListGoodsReceiptsPageOfSuppliers(ctx, db.ListGoodsReceiptsPageOfSuppliersParams{SupplierIds: sc.suppliers, TenantID: tid,
			CursorCreatedAt: at, CursorID: id, RowLimit: n})
		return convertRows(got, func(x db.ListGoodsReceiptsPageOfSuppliersRow) db.ListGoodsReceiptsPageRow {
			return db.ListGoodsReceiptsPageRow(x)
		}), err
	default:
		return q.ListGoodsReceiptsPage(ctx, db.ListGoodsReceiptsPageParams{TenantID: tid, NumberSeq: sc.number,
			CursorCreatedAt: at, CursorID: id, RowLimit: n})
	}
}

// BillsOf lists the bills that cover a receipt.
func (r ReceiptReader) BillsOf(ctx context.Context, tenantID tenant.ID, receiptID string) ([]query.LinkedDoc, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	rid, err := optUUID(receiptID)
	if err != nil {
		return nil, err
	}
	var out []query.LinkedDoc
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.BillsOfReceipt(ctx, db.BillsOfReceiptParams{TenantID: tid, GrnID: rid, RowLimit: 50})
		for _, x := range rows {
			out = append(out, query.LinkedDoc{Kind: "bill", ID: idStr(x.ID), Number: x.NumberSeq, Label: x.InvoiceNo})
		}
		return qerr
	})
	return out, err
}

// ----- bills and payables --------------------------------------------------------------

// BillReader is the [query.BillReader] of the module.
type BillReader struct{ *Reader }

var _ query.BillReader = BillReader{}

// ListPage lists bills, newest first.
func (r BillReader) ListPage(ctx context.Context, tenantID tenant.ID, supplierID string, p query.Page) (pagination.Page[query.BillRow], error) {
	sc, err := scopeOf(supplierID, p.Search)
	if err != nil {
		return pagination.Page[query.BillRow]{}, err
	}
	return readKeyset(ctx, r.Reader, tenantID, p, func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID) ([]query.BillRow, error) {
		rows, qerr := billRows(ctx, q, sc, tid, at, id, limit(p))
		rows = ofSupplier(rows, sc.numberOf, func(x db.ListBillsPageRow) pgtype.UUID { return x.SupplierID })
		out := make([]query.BillRow, 0, len(rows))
		for _, x := range rows {
			out = append(out, query.BillRow{ID: idStr(x.ID), Number: x.NumberSeq, SupplierID: idStr(x.SupplierID), SupplierName: x.SupplierName,
				InvoiceNo: x.InvoiceNo, BillDate: pgconv.TimeFromPgDate(x.BillDate), DueOn: pgconv.TimeFromPgDate(x.DueOn), Review: x.Review,
				TotalPaise: x.TotalPaise, OutstandingPaise: x.OutstandingPaise, CreatedAt: pgconv.TimeFromPg(x.CreatedAt)})
		}
		return out, qerr
	}, func(x query.BillRow) pagination.Cursor { return pagination.Cursor{SortValue: x.CreatedAt, ID: x.ID} })
}

// billRows reads one page of bills through the statement of its scope: one supplier, or the suppliers a
// search named, are walked a seek at a time (ListBillsPageOfSuppliers).
func billRows(ctx context.Context, q *db.Queries, sc listScope,
	tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID, n int32) ([]db.ListBillsPageRow, error) {
	switch {
	case sc.empty:
		return nil, nil
	case sc.suppliers != nil:
		got, err := q.ListBillsPageOfSuppliers(ctx, db.ListBillsPageOfSuppliersParams{SupplierIds: sc.suppliers, TenantID: tid,
			CursorCreatedAt: at, CursorID: id, RowLimit: n})
		return convertRows(got, func(x db.ListBillsPageOfSuppliersRow) db.ListBillsPageRow { return db.ListBillsPageRow(x) }), err
	default:
		return q.ListBillsPage(ctx, db.ListBillsPageParams{TenantID: tid, NumberSeq: sc.number, CursorCreatedAt: at, CursorID: id, RowLimit: n})
	}
}

// payablesFirstDue is the due date before every real one: the first page of the ascending payables keyset.
var payablesFirstDue = time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)

// Payables lists what is owed, by due date then id.
func (r BillReader) Payables(ctx context.Context, tenantID tenant.ID, f query.PayablesFilter, p query.Page) (pagination.Page[query.PayableRow], error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return pagination.Page[query.PayableRow]{}, err
	}
	sid, err := optUUID(f.Supplier)
	if err != nil {
		return pagination.Page[query.PayableRow]{}, err
	}
	due, cid := payablesFirstDue, pgconv.PgUUID(uuid.Nil)
	if p.Cursor.ID != "" {
		u, perr := optUUID(p.Cursor.ID)
		if perr != nil {
			return pagination.Page[query.PayableRow]{}, perr
		}
		due, cid = p.Cursor.SortValue, u
	}
	var rows []query.PayableRow
	args := db.ListPayablesPageParams{Today: pgconv.PgDate(f.Today), TenantID: tid,
		MinDaysPastDue: intPtr32(f.MinDays), MaxDaysPastDue: intPtr32(f.MaxDays), CursorDueOn: pgconv.PgDate(due), CursorID: cid, RowLimit: limit(p),
		MissingBillNumber: f.Missing == openingpayable.FieldBillNumber}
	err = r.readList(ctx, tenantID, func(q *db.Queries) error {
		got, qerr := payableRows(ctx, q, sid, args)
		for _, x := range got {
			rows = append(rows, query.PayableRow{Kind: x.Kind, ID: idStr(x.ID), Number: x.NumberSeq, SupplierID: idStr(x.SupplierID), SupplierName: x.SupplierName,
				InvoiceNo: x.InvoiceNo, BillDate: pgconv.TimeFromPgDate(x.BillDate), DueOn: pgconv.TimeFromPgDate(x.DueOn), Review: x.Review,
				TotalPaise: x.TotalPaise, OutstandingPaise: x.OutstandingPaise, DaysPastDue: int(x.DaysPastDue)})
		}
		if qerr != nil {
			return qerr
		}
		return fillSupplierCredit(ctx, q, tid, rows)
	})
	if err != nil {
		return pagination.Page[query.PayableRow]{}, err
	}
	return pageOf(rows, p, func(x query.PayableRow) pagination.Cursor { return pagination.Cursor{SortValue: x.DueOn, ID: x.ID} })
}

// payableRows reads one page of payables: the company's, or one supplier's walked a seek at a time
// (ListPayablesPageOfSupplier).
func payableRows(ctx context.Context, q *db.Queries, supplier pgtype.UUID, a db.ListPayablesPageParams) ([]db.ListPayablesPageRow, error) {
	if !supplier.Valid {
		return q.ListPayablesPage(ctx, a)
	}
	got, err := q.ListPayablesPageOfSupplier(ctx, db.ListPayablesPageOfSupplierParams{Today: a.Today, RowLimit: a.RowLimit, TenantID: a.TenantID,
		SupplierID: supplier, MissingBillNumber: a.MissingBillNumber, MinDaysPastDue: a.MinDaysPastDue, MaxDaysPastDue: a.MaxDaysPastDue,
		CursorDueOn: a.CursorDueOn, CursorID: a.CursorID})
	return convertRows(got, func(x db.ListPayablesPageOfSupplierRow) db.ListPayablesPageRow { return db.ListPayablesPageRow(x) }), err
}

func intPtr32(v *int) *int32 {
	if v == nil {
		return nil
	}
	n := int32(*v) //nolint:gosec // an ageing bucket bound, 0..61
	return &n
}

// Ageing reads the company's payables by days past due at today.
func (r BillReader) Ageing(ctx context.Context, tenantID tenant.ID, today time.Time) (query.Ageing, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return query.Ageing{}, err
	}
	var out query.Ageing
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		row, qerr := q.PayablesAgeing(ctx, db.PayablesAgeingParams{Today: pgconv.PgDate(today), Soon: pgconv.PgDate(today.AddDate(0, 0, query.SoonDays)), TenantID: tid})
		out = query.Ageing{
			NotDue: query.Bucket{Count: row.NotDueCount, AmountPaise: row.NotDuePaise}, Days1To15: query.Bucket{Count: row.D115Count, AmountPaise: row.D115Paise},
			Days16To30: query.Bucket{Count: row.D1630Count, AmountPaise: row.D1630Paise}, Days31To60: query.Bucket{Count: row.D3160Count, AmountPaise: row.D3160Paise},
			Over60: query.Bucket{Count: row.Over60Count, AmountPaise: row.Over60Paise}, DueSoon: query.Bucket{Count: row.DueSoonCount, AmountPaise: row.DueSoonPaise},
		}
		return qerr
	})
	return out, err
}

// ----- payments ----------------------------------------------------------------------------

// PaymentReader is the [query.PaymentReader] of the module; it is also the [command.CashLedger].
type PaymentReader struct{ *Reader }

var (
	_ query.PaymentReader = PaymentReader{}
	_ command.CashLedger  = PaymentReader{}
)

// ListPage lists supplier payments, newest first.
func (r PaymentReader) ListPage(ctx context.Context, tenantID tenant.ID, supplierID string, p query.Page) (pagination.Page[query.PaymentRow], error) {
	sid, err := optUUID(supplierID)
	if err != nil {
		return pagination.Page[query.PaymentRow]{}, err
	}
	return readKeyset(ctx, r.Reader, tenantID, p, func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID) ([]query.PaymentRow, error) {
		rows, qerr := paymentRows(ctx, q, sid, tid, at, id, limit(p))
		out := make([]query.PaymentRow, 0, len(rows))
		for _, x := range rows {
			out = append(out, query.PaymentRow{ID: idStr(x.ID), Number: x.NumberSeq, SupplierID: idStr(x.SupplierID), SupplierName: x.SupplierName,
				AmountPaise: x.AmountPaise, Method: x.Method, Reference: x.Reference, PaidOn: pgconv.TimeFromPgDate(x.PaidOn),
				OnAccountPaise: x.OnAccountPaise, CreatedAt: pgconv.TimeFromPg(x.CreatedAt), CancelledAt: pgconv.TimePtrFromPg(x.CancelledAt)})
		}
		return out, qerr
	}, func(x query.PaymentRow) pagination.Cursor { return pagination.Cursor{SortValue: x.CreatedAt, ID: x.ID} })
}

// paymentRows reads one page of payments: the company's, or one supplier's walked a seek at a time
// (ListSupplierPaymentsPageOfSuppliers).
func paymentRows(ctx context.Context, q *db.Queries, supplier pgtype.UUID,
	tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID, n int32) ([]db.ListSupplierPaymentsPageRow, error) {
	if !supplier.Valid {
		return q.ListSupplierPaymentsPage(ctx, db.ListSupplierPaymentsPageParams{TenantID: tid, CursorCreatedAt: at, CursorID: id, RowLimit: n})
	}
	got, err := q.ListSupplierPaymentsPageOfSuppliers(ctx, db.ListSupplierPaymentsPageOfSuppliersParams{SupplierIds: []pgtype.UUID{supplier}, TenantID: tid,
		CursorCreatedAt: at, CursorID: id, RowLimit: n})
	return convertRows(got, func(x db.ListSupplierPaymentsPageOfSuppliersRow) db.ListSupplierPaymentsPageRow {
		return db.ListSupplierPaymentsPageRow(x)
	}), err
}

// CashPaidOn answers the cash already paid to one supplier on a day.
func (r PaymentReader) CashPaidOn(ctx context.Context, tenantID tenant.ID, supplierID string, day time.Time) (int64, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return 0, err
	}
	sid, err := optUUID(supplierID)
	if err != nil {
		return 0, err
	}
	var cash int64
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		var qerr error
		cash, qerr = q.CashPaidToSupplierOn(ctx, db.CashPaidToSupplierOnParams{TenantID: tid, SupplierID: sid, PaidOn: pgconv.PgDate(day)})
		return qerr
	})
	return cash, err
}

// ----- debit notes ---------------------------------------------------------------------------

// DebitNoteReader is the [query.DebitNoteReader] of the module.
type DebitNoteReader struct{ *Reader }

var _ query.DebitNoteReader = DebitNoteReader{}

// ListPage lists debit notes, newest first.
func (r DebitNoteReader) ListPage(ctx context.Context, tenantID tenant.ID, supplierID string, p query.Page) (pagination.Page[query.DebitNoteRow], error) {
	sc, err := scopeOf(supplierID, p.Search)
	if err != nil {
		return pagination.Page[query.DebitNoteRow]{}, err
	}
	return readKeyset(ctx, r.Reader, tenantID, p, func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID) ([]query.DebitNoteRow, error) {
		rows, qerr := debitNoteRows(ctx, q, sc, tid, at, id, limit(p))
		rows = ofSupplier(rows, sc.numberOf, func(x db.ListDebitNotesPageRow) pgtype.UUID { return x.SupplierID })
		out := make([]query.DebitNoteRow, 0, len(rows))
		for _, x := range rows {
			bill := ""
			if x.BillID.Valid {
				bill = idStr(x.BillID)
			}
			out = append(out, query.DebitNoteRow{ID: idStr(x.ID), Number: x.NumberSeq, SupplierID: idStr(x.SupplierID), SupplierName: x.SupplierName,
				BillID: bill, Reason: x.Reason, SupplierCreditRef: x.SupplierCreditRef, AmountPaise: x.AmountPaise, CreatedAt: pgconv.TimeFromPg(x.CreatedAt),
				Status: x.Status, FailedAt: pgconv.TimeFromPg(x.FailedAt), RequestedAt: pgconv.TimeFromPg(x.RequestedAt),
				Failure: debitnote.Failure{Code: debitnote.FailureCode(x.FailureCode), BatchID: x.FailureBatchID}})
		}
		return out, qerr
	}, func(x query.DebitNoteRow) pagination.Cursor {
		return pagination.Cursor{SortValue: x.CreatedAt, ID: x.ID}
	})
}

// debitNoteRows reads one page of debit notes through the statement of its scope: one supplier, or the
// suppliers a search named, are walked a seek at a time (ListDebitNotesPageOfSuppliers).
func debitNoteRows(ctx context.Context, q *db.Queries, sc listScope,
	tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID, n int32) ([]db.ListDebitNotesPageRow, error) {
	switch {
	case sc.empty:
		return nil, nil
	case sc.suppliers != nil:
		got, err := q.ListDebitNotesPageOfSuppliers(ctx, db.ListDebitNotesPageOfSuppliersParams{SupplierIds: sc.suppliers, TenantID: tid,
			CursorCreatedAt: at, CursorID: id, RowLimit: n})
		return convertRows(got, func(x db.ListDebitNotesPageOfSuppliersRow) db.ListDebitNotesPageRow {
			return db.ListDebitNotesPageRow(x)
		}), err
	default:
		return q.ListDebitNotesPage(ctx, db.ListDebitNotesPageParams{TenantID: tid, NumberSeq: sc.number, CursorCreatedAt: at, CursorID: id, RowLimit: n})
	}
}

// ----- statement -------------------------------------------------------------------------------

// StatementReader is the [query.StatementReader] of the module.
type StatementReader struct{ *Reader }

var _ query.StatementReader = StatementReader{}

// Statement lists one supplier's bills, payments and debit notes, newest first.
func (r StatementReader) Statement(ctx context.Context, tenantID tenant.ID, supplierID string, p query.Page) (pagination.Page[query.LedgerRow], error) {
	sid, err := optUUID(supplierID)
	if err != nil {
		return pagination.Page[query.LedgerRow]{}, err
	}
	return readKeyset(ctx, r.Reader, tenantID, p, func(q *db.Queries, tid pgtype.UUID, at pgtype.Timestamptz, id pgtype.UUID) ([]query.LedgerRow, error) {
		rows, qerr := q.SupplierStatement(ctx, db.SupplierStatementParams{TenantID: tid, SupplierID: sid, CursorCreatedAt: at, CursorID: id, RowLimit: limit(p),
			BusinessDayOffsetMinutes: businessDayOffset()})
		out := make([]query.LedgerRow, 0, len(rows))
		for _, x := range rows {
			out = append(out, query.LedgerRow{Kind: x.Kind, DocNumber: x.DocNumber, DocID: idStr(x.DocID), Number: x.NumberSeq, DocDate: pgconv.TimeFromPgDate(x.DocDate),
				DebitPaise: x.DebitPaise, CreditPaise: x.CreditPaise, CreatedAt: pgconv.TimeFromPg(x.CreatedAt)})
		}
		return out, qerr
	}, func(x query.LedgerRow) pagination.Cursor {
		return pagination.Cursor{SortValue: x.CreatedAt, ID: x.DocID}
	})
}

// fillSupplierCredit sets each payables row's SupplierCreditPaise: one aggregate read for the page's distinct suppliers
// (purchase.supplier_on_account_paise each), never one per row. No rows read nothing.
func fillSupplierCredit(ctx context.Context, q *db.Queries, tenant pgtype.UUID, rows []query.PayableRow) error {
	if len(rows) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(rows))
	suppliers := make([]pgtype.UUID, 0, len(rows))
	for _, r := range rows {
		if seen[r.SupplierID] {
			continue
		}
		seen[r.SupplierID] = true
		u, err := optUUID(r.SupplierID)
		if err != nil {
			return err
		}
		suppliers = append(suppliers, u)
	}
	got, err := q.ListSupplierCreditToApplyOfSuppliers(ctx, db.ListSupplierCreditToApplyOfSuppliersParams{TenantID: tenant, SupplierIds: suppliers})
	if err != nil {
		return fmt.Errorf("purchase payables: suppliers' credit: %w", err)
	}
	credit := make(map[string]int64, len(got))
	for _, c := range got {
		credit[idStr(c.SupplierID)] = c.CreditToApplyPaise
	}
	for i := range rows {
		rows[i].SupplierCreditPaise = credit[rows[i].SupplierID]
	}
	return nil
}
