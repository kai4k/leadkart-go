package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// InvoiceRepository is the pgx/sqlc-backed [invoice.Repository]. Append-only.
type InvoiceRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewInvoiceRepository wires the repository.
func NewInvoiceRepository(pool *pgxpool.Pool, tx *pg.Transactor) *InvoiceRepository {
	return &InvoiceRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var _ invoice.Repository = (*InvoiceRepository)(nil)

// Add inserts a new Invoice and its sales-ledger row. A 23505 on the order partial-unique index maps to
// [invoice.ErrAlreadyExistsForOrder]. Joins a surrounding UoW tx when present. It writes no receivable: the
// invoice's receivable is opened by orders.invoice_issued.v1 in a money transaction (plan 2 Task 3), so the issue
// holds only its order's lock and never the customer's money lock.
func (r *InvoiceRepository) Add(ctx context.Context, inv *invoice.Invoice) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, inv)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(inv.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, inv)
	})
}

func (r *InvoiceRepository) addOnTx(ctx context.Context, tx pgx.Tx, inv *invoice.Invoice) error {
	params, err := insertInvoiceParams(inv)
	if err != nil {
		return err
	}
	q := r.q.WithTx(tx)
	if err := q.InsertInvoice(ctx, params); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_orders_invoices_order" {
			return invoice.ErrAlreadyExistsForOrder
		}
		return fmt.Errorf("orders repo: insert invoice: %w", err)
	}
	if err := q.InsertSalesLedgerForInvoice(ctx, db.InsertSalesLedgerForInvoiceParams{TenantID: params.TenantID, InvoiceID: params.ID}); err != nil {
		return fmt.Errorf("orders repo: sales ledger of invoice: %w", err)
	}
	return nil
}

// GetByID returns the invoice or [invoice.ErrNotFound], tenant-scoped.
func (r *InvoiceRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id invoice.ID) (*invoice.Invoice, error) {
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("orders repo: parse invoice id %q: %w", id, err)
	}
	return r.getOne(ctx, tenantID, func(ctx context.Context, q *db.Queries) (db.OrdersInvoice, error) {
		return q.GetInvoiceByID(ctx, pgconv.PgUUID(lid))
	})
}

// GetByOrderID returns the order's invoice or [invoice.ErrNotFound].
func (r *InvoiceRepository) GetByOrderID(ctx context.Context, tenantID tenancy.ID, orderID order.ID) (*invoice.Invoice, error) {
	oid, err := uuid.Parse(orderID.String())
	if err != nil {
		return nil, fmt.Errorf("orders repo: parse order id %q: %w", orderID, err)
	}
	return r.getOne(ctx, tenantID, func(ctx context.Context, q *db.Queries) (db.OrdersInvoice, error) {
		return q.GetInvoiceByOrderID(ctx, pgconv.PgUUID(oid))
	})
}

// getOne reads one invoice. Inside a surrounding UoW tx it reads THROUGH that
// tx: a read that took a second pooled connection while its caller holds one
// deadlocks the pool once the concurrent callers reach the pool size (every
// connection held by a caller waiting for one more).
func (r *InvoiceRepository) getOne(
	ctx context.Context, tenantID tenancy.ID,
	query func(context.Context, *db.Queries) (db.OrdersInvoice, error),
) (*invoice.Invoice, error) {
	var out *invoice.Invoice
	run := func(ctx context.Context, tx pgx.Tx) error {
		row, gerr := query(ctx, r.q.WithTx(tx))
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return invoice.ErrNotFound
			}
			return fmt.Errorf("orders repo: get invoice: %w", gerr)
		}
		hydrated, herr := invoiceRowToAggregate(row)
		if herr != nil {
			return herr
		}
		out = hydrated
		return nil
	}
	var err error
	if tx, ok := pg.TxFromContext(ctx); ok {
		err = run(ctx, tx)
	} else {
		err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ----- mappers --------------------------------------------------------------

func insertInvoiceParams(inv *invoice.Invoice) (db.InsertInvoiceParams, error) {
	iid, err := uuid.Parse(inv.ID().String())
	if err != nil {
		return db.InsertInvoiceParams{}, fmt.Errorf("orders repo: parse invoice id: %w", err)
	}
	tid, err := uuid.Parse(inv.TenantID().String())
	if err != nil {
		return db.InsertInvoiceParams{}, fmt.Errorf("orders repo: parse tenant id: %w", err)
	}
	oid, err := uuid.Parse(inv.OrderID().String())
	if err != nil {
		return db.InsertInvoiceParams{}, fmt.Errorf("orders repo: parse order id: %w", err)
	}
	items, err := marshalLineItems(inv.LineItems())
	if err != nil {
		return db.InsertInvoiceParams{}, err
	}
	taxLines, err := marshalTaxLines(inv.TaxLines())
	if err != nil {
		return db.InsertInvoiceParams{}, err
	}
	issuer := inv.Issuer()
	issuedBy, err := optionalUUID("issued_by", issuer.MembershipID.String())
	if err != nil {
		return db.InsertInvoiceParams{}, err
	}
	issuedByOperator, err := optionalUUID("issued_by_operator_person", issuer.OperatorPersonID)
	if err != nil {
		return db.InsertInvoiceParams{}, err
	}
	buyer := inv.Buyer()
	lead, err := uuid.Parse(buyer.LeadID)
	if err != nil {
		return db.InsertInvoiceParams{}, fmt.Errorf("orders repo: parse customer id: %w", err)
	}
	blocks, err := marshalInvoiceBlocks(inv)
	if err != nil {
		return db.InsertInvoiceParams{}, err
	}
	n := inv.Number()
	return db.InsertInvoiceParams{
		ID:                       pgconv.PgUUID(iid),
		TenantID:                 pgconv.PgUUID(tid),
		OrderID:                  pgconv.PgUUID(oid),
		CustomerLeadID:           pgconv.PgUUID(lead),
		BuyerName:                buyer.Name,
		BuyerGstin:               buyer.GSTIN,
		SellerGstin:              inv.Seller().GSTIN,
		Buyer:                    blocks.buyer,
		Seller:                   blocks.seller,
		PaymentDetails:           blocks.payment,
		Terms:                    blocks.terms,
		NumberKind:               n.Kind().String(),
		NumberFinancialYear:      n.FinancialYear().String(),
		NumberSeq:                n.Seq(),
		NumberDisplay:            n.String(),
		LineItems:                items,
		TaxLines:                 taxLines,
		SubtotalPaise:            inv.SubtotalPaise(),
		TaxPaise:                 inv.TaxPaise(),
		GrandTotalPaise:          inv.GrandTotalPaise(),
		IssuedAt:                 pgconv.PgRequiredTimestamp(inv.IssuedAt()),
		IssuedByMembershipID:     issuedBy,
		IssuedByOperatorPersonID: issuedByOperator,
		TermsDays:                int32(inv.TermsDays()), //nolint:gosec // 0..365, validated by the aggregate
		DueOn:                    pgconv.PgDate(inv.DueOn()),
		CompanyStateCode:         inv.TaxBasis().CompanyState,
		PlaceOfSupply:            inv.TaxBasis().PlaceOfSupply,
		RoundOffRule:             inv.TaxBasis().RoundOff,
		CgstPaise:                inv.Totals().Tax.CGST,
		SgstPaise:                inv.Totals().Tax.SGST,
		IgstPaise:                inv.Totals().Tax.IGST,
		RoundOffPaise:            inv.Totals().RoundOffPaise,
	}, nil
}

func invoiceRowToAggregate(row db.OrdersInvoice) (*invoice.Invoice, error) {
	items, err := unmarshalLineItems(row.LineItems)
	if err != nil {
		return nil, err
	}
	taxLines, err := unmarshalTaxLines(row.TaxLines)
	if err != nil {
		return nil, err
	}
	blocks, err := unmarshalInvoiceBlocks(row)
	if err != nil {
		return nil, err
	}
	// the number as it was printed: the legal record, never re-derived from today's prefix
	num := invoicenumber.Restore(invoicenumber.Kind(row.NumberKind), invoicenumber.FinancialYear(row.NumberFinancialYear), row.NumberSeq, row.NumberDisplay)
	basis, totals := salesTax(quotation.TaxBasis{CompanyState: row.CompanyStateCode, PlaceOfSupply: row.PlaceOfSupply, RoundOff: row.RoundOffRule}, row.SubtotalPaise,
		row.CgstPaise, row.SgstPaise, row.IgstPaise, row.RoundOffPaise, row.GrandTotalPaise)
	return invoice.UnmarshalFromDB(invoice.Snapshot{
		TaxBasis:  basis,
		Totals:    totals,
		ID:        invoice.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:  tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		OrderID:   order.ID(pgconv.UUIDFromPg(row.OrderID).String()),
		Number:    num,
		Buyer:     blocks.buyer,
		Seller:    blocks.seller,
		Payment:   blocks.payment,
		Terms:     blocks.terms,
		LineItems: items,
		TaxLines:  taxLines,
		IssuedAt:  pgconv.TimeFromPg(row.IssuedAt),
		Issuer:    invoice.Issuer{MembershipID: memberid.ID(optionalID(row.IssuedByMembershipID)), OperatorPersonID: optionalID(row.IssuedByOperatorPersonID)},
		TermsDays: int(row.TermsDays),
		DueOn:     pgconv.TimeFromPgDate(row.DueOn),
	}), nil
}
