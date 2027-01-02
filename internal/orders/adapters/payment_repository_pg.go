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
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

// PaymentRepository is the pgx/sqlc-backed [payment.Repository]. Append-only.
type PaymentRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewPaymentRepository wires the repository.
func NewPaymentRepository(pool *pgxpool.Pool, tx *pg.Transactor) *PaymentRepository {
	return &PaymentRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var _ payment.Repository = (*PaymentRepository)(nil)

// Add inserts a new Payment. A 23505 on the external-reference partial-unique
// index maps to [payment.ErrAlreadyExistsForExternalReference].
func (r *PaymentRepository) Add(ctx context.Context, p *payment.Payment) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, p)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(p.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, p)
	})
}

// addOnTx inserts the payment, then recomputes the order's receivable, under the customer's money lock the caller
// holds (the refresh checks it): the insert takes only the KEY SHARE lock of its foreign key on the order.
func (r *PaymentRepository) addOnTx(ctx context.Context, tx pgx.Tx, p *payment.Payment) error {
	params, err := insertPaymentParams(p)
	if err != nil {
		return err
	}
	q := r.q.WithTx(tx)
	rows, err := q.InsertPayment(ctx, params)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			switch pgErr.ConstraintName {
			case "uq_orders_payments_reference_round":
				return payment.ErrAlreadyExistsForExternalReference
			case "uq_orders_payments_reverses":
				return payment.ErrAlreadyReversed
			}
		}
		return fmt.Errorf("orders repo: insert payment: %w", err)
	}
	if rows == 0 {
		// The insert reads the payment's customer from the order: no such order for the company, nothing written.
		return order.ErrNotFound
	}
	return refreshReceivable(ctx, tx, params.TenantID, params.OrderID)
}

// GetByID returns the payment or [payment.ErrNotFound].
func (r *PaymentRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id payment.ID) (*payment.Payment, error) {
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("orders repo: parse payment id %q: %w", id, err)
	}
	var out *payment.Payment
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, gerr := r.q.WithTx(tx).GetPaymentByID(ctx, pgconv.PgUUID(lid))
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return payment.ErrNotFound
			}
			return fmt.Errorf("orders repo: get payment: %w", gerr)
		}
		hydrated, herr := paymentRowToAggregate(row)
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

// ListByOrder returns the order's payments in receipt order. It joins the caller's transaction when there is one (a
// cheque token reads them under the order's lock): a second connection inside a transaction is the trap ADR 0072 named.
func (r *PaymentRepository) ListByOrder(ctx context.Context, tenantID tenancy.ID, orderID order.ID) ([]*payment.Payment, error) {
	oid, err := uuid.Parse(orderID.String())
	if err != nil {
		return nil, fmt.Errorf("orders repo: parse order id %q: %w", orderID, err)
	}
	var out []*payment.Payment
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, gerr := r.q.WithTx(tx).ListPaymentsByOrder(ctx, pgconv.PgUUID(oid))
		if gerr != nil {
			return fmt.Errorf("orders repo: list payments: %w", gerr)
		}
		out = make([]*payment.Payment, 0, len(rows))
		for _, row := range rows {
			hydrated, herr := paymentRowToAggregate(row)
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

// ----- mappers --------------------------------------------------------------

func insertPaymentParams(p *payment.Payment) (db.InsertPaymentParams, error) {
	pid, err := uuid.Parse(p.ID().String())
	if err != nil {
		return db.InsertPaymentParams{}, fmt.Errorf("orders repo: parse payment id: %w", err)
	}
	tid, err := uuid.Parse(p.TenantID().String())
	if err != nil {
		return db.InsertPaymentParams{}, fmt.Errorf("orders repo: parse tenant id: %w", err)
	}
	oid, err := uuid.Parse(p.OrderID().String())
	if err != nil {
		return db.InsertPaymentParams{}, fmt.Errorf("orders repo: parse order id: %w", err)
	}
	recordedBy, err := uuid.Parse(p.RecordedByMembership().String())
	if err != nil {
		return db.InsertPaymentParams{}, fmt.Errorf("orders repo: parse recorded_by: %w", err)
	}
	var chequeID pgtype.UUID
	if p.ChequeID() != "" {
		cid, perr := uuid.Parse(p.ChequeID())
		if perr != nil {
			return db.InsertPaymentParams{}, fmt.Errorf("orders repo: parse cheque id: %w", perr)
		}
		chequeID = pgconv.PgUUID(cid)
	}
	var reverses pgtype.UUID
	if of := p.ReversesPaymentID(); !of.IsZero() {
		rid, perr := uuid.Parse(of.String())
		if perr != nil {
			return db.InsertPaymentParams{}, fmt.Errorf("orders repo: parse reversed payment id: %w", perr)
		}
		reverses = pgconv.PgUUID(rid)
	}
	var presentation *int32
	if n := p.ChequePresentation(); n > 0 {
		v := int32(n) //nolint:gosec // a presentation count is small
		presentation = &v
	}
	return db.InsertPaymentParams{
		ReversesPaymentID:      reverses,
		ChequeID:               chequeID,
		ChequePresentation:     presentation,
		ID:                     pgconv.PgUUID(pid),
		TenantID:               pgconv.PgUUID(tid),
		OrderID:                pgconv.PgUUID(oid),
		Kind:                   p.Kind().String(),
		Method:                 p.Method().String(),
		AmountPaise:            p.AmountPaise(),
		ExternalReference:      p.ExternalReference(),
		Notes:                  p.Notes(),
		ReceivedAt:             pgconv.PgRequiredTimestamp(p.ReceivedAt()),
		RecordedAt:             pgconv.PgRequiredTimestamp(p.RecordedAt()),
		RecordedByMembershipID: pgconv.PgUUID(recordedBy),
	}, nil
}

func paymentRowToAggregate(row db.OrdersPayment) (*payment.Payment, error) {
	chequeID := ""
	if row.ChequeID.Valid {
		chequeID = pgconv.UUIDFromPg(row.ChequeID).String()
	}
	presentation := 0
	if row.ChequePresentation != nil {
		presentation = int(*row.ChequePresentation)
	}
	reverses := payment.ID("")
	if row.ReversesPaymentID.Valid {
		reverses = payment.ID(pgconv.UUIDFromPg(row.ReversesPaymentID).String())
	}
	return payment.UnmarshalFromDB(payment.Snapshot{
		ReversesPaymentID:    reverses,
		ChequeID:             chequeID,
		ChequePresentation:   presentation,
		ID:                   payment.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:             tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		OrderID:              order.ID(pgconv.UUIDFromPg(row.OrderID).String()),
		Kind:                 payment.Kind(row.Kind),
		Method:               payment.Method(row.Method),
		AmountPaise:          row.AmountPaise,
		ExternalReference:    row.ExternalReference,
		Notes:                row.Notes,
		ReceivedAt:           pgconv.TimeFromPg(row.ReceivedAt),
		RecordedAt:           pgconv.TimeFromPg(row.RecordedAt),
		RecordedByMembership: memberid.ID(pgconv.UUIDFromPg(row.RecordedByMembershipID).String()),
	}), nil
}
