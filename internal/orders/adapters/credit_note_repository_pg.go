package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// CreditNoteRepository is the pgx/sqlc-backed [creditnote.Repository].
// Append-only.
type CreditNoteRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewCreditNoteRepository wires the repository.
func NewCreditNoteRepository(pool *pgxpool.Pool, tx *pg.Transactor) *CreditNoteRepository {
	return &CreditNoteRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var (
	_ creditnote.Repository        = (*CreditNoteRepository)(nil)
	_ creditnote.RestockRepository = (*CreditNoteRepository)(nil)
)

// Add inserts a new CreditNote. A 23505 on the cancellation partial-unique
// index maps to [creditnote.ErrCancellationAlreadyExists].
func (r *CreditNoteRepository) Add(ctx context.Context, c *creditnote.CreditNote) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, c)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(c.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, c)
	})
}

func (r *CreditNoteRepository) addOnTx(ctx context.Context, tx pgx.Tx, c *creditnote.CreditNote) error {
	params, err := insertCreditNoteParams(c)
	if err != nil {
		return err
	}
	q := r.q.WithTx(tx)
	// a note against an opening bill has no order, and no row in the sales ledger
	var orderID pgtype.UUID
	if params.InvoiceID.Valid {
		if orderID, err = orderOfInvoice(ctx, q, params.TenantID, params.InvoiceID); err != nil {
			return err
		}
	}
	if err := q.InsertCreditNote(ctx, params); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			switch pgErr.ConstraintName {
			case "uq_orders_credit_notes_cancellation":
				return creditnote.ErrCancellationAlreadyExists
			case "uq_orders_credit_notes_reverses":
				return creditnote.ErrAlreadyReversed
			}
		}
		return fmt.Errorf("orders repo: insert credit note: %w", err)
	}
	if rs := c.Restock(); rs != nil {
		if err := q.InsertCreditNoteRestock(ctx, db.InsertCreditNoteRestockParams{
			TenantID: params.TenantID, CreditNoteID: params.ID, RequestedAt: pgconv.PgRequiredTimestamp(rs.RequestedAt()),
		}); err != nil {
			return fmt.Errorf("orders repo: insert credit note restock: %w", err)
		}
	}
	if !params.InvoiceID.Valid {
		return refreshOpeningReceivables(ctx, tx, params.TenantID, []pgtype.UUID{params.OpeningReceivableID})
	}
	if err := q.InsertSalesLedgerForCreditNote(ctx, db.InsertSalesLedgerForCreditNoteParams{TenantID: params.TenantID, CreditNoteID: params.ID}); err != nil {
		return fmt.Errorf("orders repo: sales ledger of credit note: %w", err)
	}
	return refreshReceivable(ctx, tx, params.TenantID, orderID)
}

// GetByID returns the credit note or [creditnote.ErrNotFound].
func (r *CreditNoteRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id creditnote.ID) (*creditnote.CreditNote, error) {
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("orders repo: parse credit note id %q: %w", id, err)
	}
	var out *creditnote.CreditNote
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, gerr := r.q.WithTx(tx).GetCreditNoteByID(ctx, pgconv.PgUUID(lid))
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return creditnote.ErrNotFound
			}
			return fmt.Errorf("orders repo: get credit note: %w", gerr)
		}
		hydrated, herr := creditNoteRowToAggregate(row.OrdersCreditNote, restockColumns{
			row.RequestedAt, row.RestockedAt, row.ReversalRequestID, row.ReversalRequestedAt, row.ReversalRequestedBy, row.ReversalReason, row.ReversalRefusal, row.ReversalOperatorPersonID,
		})
		if herr != nil {
			return herr
		}
		out = hydrated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListByInvoice returns every credit note on the invoice in issue order.
func (r *CreditNoteRepository) ListByInvoice(ctx context.Context, tenantID tenancy.ID, invoiceID invoice.ID) ([]*creditnote.CreditNote, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("orders repo: parse tenant id %q: %w", tenantID, err)
	}
	iid, err := uuid.Parse(invoiceID.String())
	if err != nil {
		return nil, fmt.Errorf("orders repo: parse invoice id %q: %w", invoiceID, err)
	}
	var out []*creditnote.CreditNote
	run := func(ctx context.Context, tx pgx.Tx) error {
		rows, gerr := r.q.WithTx(tx).ListCreditNotesByInvoice(ctx, db.ListCreditNotesByInvoiceParams{TenantID: pgconv.PgUUID(tid), InvoiceID: pgconv.PgUUID(iid)})
		if gerr != nil {
			return fmt.Errorf("orders repo: list credit notes: %w", gerr)
		}
		out = make([]*creditnote.CreditNote, 0, len(rows))
		for _, row := range rows {
			hydrated, herr := creditNoteRowToAggregate(row.OrdersCreditNote, restockColumns{
				row.RequestedAt, row.RestockedAt, row.ReversalRequestID, row.ReversalRequestedAt, row.ReversalRequestedBy, row.ReversalReason, row.ReversalRefusal, row.ReversalOperatorPersonID,
			})
			if herr != nil {
				return herr
			}
			out = append(out, hydrated)
		}
		return nil
	}
	// Inside a surrounding UoW tx, read through it: the cap check must see
	// the notes committed before the invoice lock was granted.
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

// ListByOpeningReceivable returns every credit note on the opening bill in issue order.
func (r *CreditNoteRepository) ListByOpeningReceivable(ctx context.Context, tenantID tenancy.ID, openingID openingreceivable.ID) ([]*creditnote.CreditNote, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("orders repo: parse tenant id %q: %w", tenantID, err)
	}
	oid, err := uuid.Parse(openingID.String())
	if err != nil {
		return nil, fmt.Errorf("orders repo: parse opening receivable id %q: %w", openingID, err)
	}
	var out []*creditnote.CreditNote
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, gerr := r.q.WithTx(tx).ListCreditNotesByOpening(ctx, db.ListCreditNotesByOpeningParams{TenantID: pgconv.PgUUID(tid), OpeningReceivableID: pgconv.PgUUID(oid)})
		if gerr != nil {
			return fmt.Errorf("orders repo: list credit notes: %w", gerr)
		}
		out = make([]*creditnote.CreditNote, 0, len(rows))
		for _, row := range rows {
			hydrated, herr := creditNoteRowToAggregate(row.OrdersCreditNote, restockColumns{
				row.RequestedAt, row.RestockedAt, row.ReversalRequestID, row.ReversalRequestedAt, row.ReversalRequestedBy, row.ReversalReason, row.ReversalRefusal, row.ReversalOperatorPersonID,
			})
			if herr != nil {
				return herr
			}
			out = append(out, hydrated)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateByID locks the note's restock row for fn.
func (r *CreditNoteRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id creditnote.ID, fn func(*creditnote.Restock) (bool, error)) error {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return fmt.Errorf("orders repo: parse tenant id %q: %w", tenantID, err)
	}
	nid, err := uuid.Parse(id.String())
	if err != nil {
		return fmt.Errorf("orders repo: parse credit note id %q: %w", id, err)
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetCreditNoteRestockForUpdate(ctx, db.GetCreditNoteRestockForUpdateParams{TenantID: pgconv.PgUUID(tid), CreditNoteID: pgconv.PgUUID(nid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return creditnote.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orders repo: lock credit note restock: %w", err)
		}
		rs := restockColumns(row).restock()
		changed, err := fn(rs)
		if err != nil || !changed {
			return err
		}
		rv, err := reversalParams(rs.Reversal())
		if err != nil {
			return err
		}
		if err := q.UpdateCreditNoteRestock(ctx, db.UpdateCreditNoteRestockParams{
			ReversalRequestID: rv.ReversalRequestID, ReversalRequestedAt: rv.ReversalRequestedAt,
			ReversalRequestedBy: rv.ReversalRequestedBy, ReversalReason: rv.ReversalReason, ReversalRefusal: rv.ReversalRefusal,
			ReversalOperatorPersonID: rv.ReversalOperatorPersonID,
			TenantID:                 pgconv.PgUUID(tid), CreditNoteID: pgconv.PgUUID(nid),
			RequestedAt: pgconv.PgRequiredTimestamp(rs.RequestedAt()), RestockedAt: pgconv.PgTimestamp(rs.RestockedAt()),
		}); err != nil {
			return fmt.Errorf("orders repo: update credit note restock: %w", err)
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.JoinTxPgxTenant(ctx, tenantID, run)
}

// ----- mappers --------------------------------------------------------------

func insertCreditNoteParams(c *creditnote.CreditNote) (db.InsertCreditNoteParams, error) {
	cid, err := uuid.Parse(c.ID().String())
	if err != nil {
		return db.InsertCreditNoteParams{}, fmt.Errorf("orders repo: parse credit note id: %w", err)
	}
	tid, err := uuid.Parse(c.TenantID().String())
	if err != nil {
		return db.InsertCreditNoteParams{}, fmt.Errorf("orders repo: parse tenant id: %w", err)
	}
	// exactly one of the two, as the aggregate holds (orders_credit_notes_one_document_check)
	var invID, openingID pgtype.UUID
	if s := c.InvoiceID().String(); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			return db.InsertCreditNoteParams{}, fmt.Errorf("orders repo: parse invoice id: %w", err)
		}
		invID = pgconv.PgUUID(id)
	}
	if s := c.OpeningReceivableID().String(); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			return db.InsertCreditNoteParams{}, fmt.Errorf("orders repo: parse opening receivable id: %w", err)
		}
		openingID = pgconv.PgUUID(id)
	}
	issuedBy, err := uuid.Parse(c.IssuedByMembership().String())
	if err != nil {
		return db.InsertCreditNoteParams{}, fmt.Errorf("orders repo: parse issued_by: %w", err)
	}
	lines, err := marshalCreditLines(c.Lines())
	if err != nil {
		return db.InsertCreditNoteParams{}, err
	}
	var seller, buyer []byte
	if openingID.Valid {
		if seller, buyer, err = marshalParties(c.Parties()); err != nil {
			return db.InsertCreditNoteParams{}, err
		}
	}
	var reversesID pgtype.UUID
	if s := c.ReversesID().String(); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			return db.InsertCreditNoteParams{}, fmt.Errorf("orders repo: parse reversed credit note id: %w", err)
		}
		reversesID = pgconv.PgUUID(id)
	}
	n := c.Number()
	return db.InsertCreditNoteParams{
		ReversesCreditNoteID: reversesID,
		Seller:               seller,
		Buyer:                buyer,
		TaxableValuePaise:    c.TaxablePaise(),
		CgstPaise:            c.Tax().CGST,
		SgstPaise:            c.Tax().SGST,
		IgstPaise:            c.Tax().IGST,
		RoundOffPaise:        c.RoundOffPaise(),
		Lines:                lines,
		ID:                   pgconv.PgUUID(cid),
		TenantID:             pgconv.PgUUID(tid),
		InvoiceID:            invID,
		OpeningReceivableID:  openingID,
		NumberKind:           n.Kind().String(),
		NumberFinancialYear:  n.FinancialYear().String(),
		NumberSeq:            n.Seq(),
		NumberDisplay:        n.String(),
		Reason:               c.Reason(),
		AmountPaise:          c.AmountPaise(),
		IssuedAt:             pgconv.PgRequiredTimestamp(c.IssuedAt()),
		IssuedByMembershipID: pgconv.PgUUID(issuedBy),
	}, nil
}

// restockColumns are a note's restock row, null throughout for a note that took no goods back.
type restockColumns db.GetCreditNoteRestockForUpdateRow

func (c restockColumns) restock() *creditnote.Restock {
	rv := creditnote.Reversal{RequestedAt: pgconv.TimeFromPg(c.ReversalRequestedAt)}
	if c.ReversalRequestID.Valid {
		rv.RequestID = pgconv.UUIDFromPg(c.ReversalRequestID).String()
		rv.RequestedBy = memberid.ID(pgconv.UUIDFromPg(c.ReversalRequestedBy).String())
		rv.Reason = *c.ReversalReason
	}
	if c.ReversalOperatorPersonID.Valid {
		rv.OperatorPersonID = pgconv.UUIDFromPg(c.ReversalOperatorPersonID).String()
	}
	if c.ReversalRefusal != nil {
		rv.Refusal = *c.ReversalRefusal
	}
	return creditnote.RestockFromDB(pgconv.TimeFromPg(c.RequestedAt), pgconv.TimeFromPg(c.RestockedAt), rv)
}

func reversalParams(rv creditnote.Reversal) (db.UpdateCreditNoteRestockParams, error) {
	var p db.UpdateCreditNoteRestockParams
	if rv.RequestedAt.IsZero() {
		return p, nil
	}
	requestID, err := uuid.Parse(rv.RequestID)
	if err != nil {
		return p, fmt.Errorf("orders repo: parse reversal request id: %w", err)
	}
	by, err := uuid.Parse(rv.RequestedBy.String())
	if err != nil {
		return p, fmt.Errorf("orders repo: parse reversal requested_by: %w", err)
	}
	p.ReversalRequestID = pgconv.PgUUID(requestID)
	p.ReversalRequestedAt = pgconv.PgRequiredTimestamp(rv.RequestedAt)
	p.ReversalRequestedBy = pgconv.PgUUID(by)
	p.ReversalReason = &rv.Reason
	if p.ReversalOperatorPersonID, err = optionalUUID("reversal operator person id", rv.OperatorPersonID); err != nil {
		return p, err
	}
	if rv.Refusal != "" {
		p.ReversalRefusal = &rv.Refusal
	}
	return p, nil
}

func creditNoteRowToAggregate(row db.OrdersCreditNote, rc restockColumns) (*creditnote.CreditNote, error) {
	// the number as it was printed: the legal record, never re-derived from today's prefix
	num := invoicenumber.Restore(invoicenumber.Kind(row.NumberKind), invoicenumber.FinancialYear(row.NumberFinancialYear), row.NumberSeq, row.NumberDisplay)
	lines, err := unmarshalCreditLines(row.Lines)
	if err != nil {
		return nil, err
	}
	var invoiceID invoice.ID
	var openingID openingreceivable.ID
	if row.InvoiceID.Valid {
		invoiceID = invoice.ID(pgconv.UUIDFromPg(row.InvoiceID).String())
	}
	if row.OpeningReceivableID.Valid {
		openingID = openingreceivable.ID(pgconv.UUIDFromPg(row.OpeningReceivableID).String())
	}
	var parties invoice.Parties
	if openingID != "" {
		// the customer's id stays on the bill; the note prints the names and addresses only
		if parties, err = unmarshalParties(row.Seller, row.Buyer, ""); err != nil {
			return nil, err
		}
	}
	var restock *creditnote.Restock
	if rc.RequestedAt.Valid {
		restock = rc.restock()
	}
	var reversesID creditnote.ID
	if row.ReversesCreditNoteID.Valid {
		reversesID = creditnote.ID(pgconv.UUIDFromPg(row.ReversesCreditNoteID).String())
	}
	return creditnote.UnmarshalFromDB(creditnote.Snapshot{
		Restock:    restock,
		ReversesID: reversesID,
		Parties:    parties,
		ID:         creditnote.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:   tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		InvoiceID:  invoiceID, OpeningReceivableID: openingID,
		Number: num,
		Kind:   invoicenumber.Kind(row.NumberKind),
		Reason: row.Reason,
		Credit: creditnote.Credit{
			Lines: lines, TaxablePaise: row.TaxableValuePaise,
			Tax:           quotation.Tax{CGST: row.CgstPaise, SGST: row.SgstPaise, IGST: row.IgstPaise},
			RoundOffPaise: row.RoundOffPaise, AmountPaise: row.AmountPaise,
		},
		IssuedAt:           pgconv.TimeFromPg(row.IssuedAt),
		IssuedByMembership: memberid.ID(pgconv.UUIDFromPg(row.IssuedByMembershipID).String()),
	}), nil
}
