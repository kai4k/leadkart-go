package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// PaymentRepository is the pgx/sqlc-backed [payment.Repository]. Append-only.
type PaymentRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewPaymentRepository wires the repository.
func NewPaymentRepository(pool *pgxpool.Pool, tx *pg.Transactor) *PaymentRepository {
	return &PaymentRepository{tx: tx, q: db.New(pool)}
}

var _ payment.Repository = (*PaymentRepository)(nil)

// uqPaymentReference is the company's unique non-empty payment reference (migration 20261216000001).
const uqPaymentReference = "uq_purchase_supplier_payments_reference"

// Add persists a new payment and drains its events; joins the surrounding transaction. A payment is its supplier's
// money, so it is refused unless the transaction holds the supplier's money lock ([ErrMoneyLockNotHeld]). A
// non-empty reference a live payment of the company already carries is [payment.ErrDuplicateReference].
func (r *PaymentRepository) Add(ctx context.Context, p *payment.Payment) error {
	return runInTx(ctx, r.tx, p.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		if err := requireMoneyLock(ctx, tx, p.TenantID(), p.SupplierID()); err != nil {
			return err
		}
		id, err := parseID("payment id", p.ID().String())
		if err != nil {
			return err
		}
		tid, err := parseID("tenant id", p.TenantID().String())
		if err != nil {
			return err
		}
		sup, err := parseID("supplier id", p.SupplierID())
		if err != nil {
			return err
		}
		operatorUUID, err := optionalUUID("operator_person_id", p.CreatedBy().OperatorPersonID)
		if err != nil {
			return err
		}
		by, err := optionalUUID("created_by", p.CreatedBy().MembershipID.String())
		if err != nil {
			return err
		}
		if err := r.q.WithTx(tx).InsertSupplierPayment(ctx, db.InsertSupplierPaymentParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), NumberSeq: p.NumberSeq(), SupplierID: pgconv.PgUUID(sup),
			AmountPaise: p.AmountPaise(), Method: string(p.Method()), Reference: p.Reference(), PaidOn: pgconv.PgDate(p.PaidOn()),
			OnAccountPaise: p.OnAccountPaise(), CreatedAt: pgconv.PgRequiredTimestamp(p.CreatedAt()), CreatedByMembershipID: by, OperatorPersonID: operatorUUID,
		}); err != nil {
			if isUnique(err, uqPaymentReference) {
				return payment.ErrDuplicateReference
			}
			return fmt.Errorf("payment repo: insert: %w", err)
		}
		return drainEvents(ctx, tx, p.TenantID(), toAny(p.PullEvents()))
	})
}

// GetByID returns the payment or [payment.ErrNotFound].
func (r *PaymentRepository) GetByID(ctx context.Context, tenantID tenant.ID, id payment.ID) (*payment.Payment, error) {
	var out *payment.Payment
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		uid, err := parseID("payment id", id.String())
		if err != nil {
			return err
		}
		row, err := r.q.WithTx(tx).GetSupplierPaymentByID(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return paymentLookupErr(err)
		}
		out, err = rowToPayment(row)
		return err
	})
	return out, err
}

// UpdateByID row-locks the payment, runs mutator and persists what moved (the money on account, the
// cancellation, the version) with its events. Every change of a payment is its supplier's money, so it is refused
// unless the transaction holds the supplier's money lock ([ErrMoneyLockNotHeld]).
func (r *PaymentRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id payment.ID, mutator func(*payment.Payment) (bool, error)) error {
	uid, err := parseID("payment id", id.String())
	if err != nil {
		return err
	}
	return runInTxUpdate(ctx, r.tx, tenantID,
		func(ctx context.Context, tx pgx.Tx) (*payment.Payment, error) {
			row, lerr := r.q.WithTx(tx).GetSupplierPaymentByIDForUpdate(ctx, pgconv.PgUUID(uid))
			if lerr != nil {
				return nil, paymentLookupErr(lerr)
			}
			return rowToPayment(db.GetSupplierPaymentByIDRow(row))
		},
		mutator,
		func(ctx context.Context, tx pgx.Tx, p *payment.Payment) error {
			if merr := requireMoneyLock(ctx, tx, tenantID, p.SupplierID()); merr != nil {
				return merr
			}
			by := p.CancelledBy()
			byMember, perr := optionalUUID("cancelled_by_membership_id", by.MembershipID.String())
			if perr != nil {
				return perr
			}
			byOperator, perr := optionalUUID("cancelled_by_operator_person_id", by.OperatorPersonID)
			if perr != nil {
				return perr
			}
			if perr := r.q.WithTx(tx).UpdateSupplierPayment(ctx, db.UpdateSupplierPaymentParams{
				ID: pgconv.PgUUID(uid), OnAccountPaise: p.OnAccountPaise(), Version: p.Version(),
				CancelledAt: pgconv.PgTimestampPtr(p.CancelledAt()), CancelReason: p.CancelReason(),
				CancelledByMembershipID: byMember, CancelledByOperatorPersonID: byOperator,
			}); perr != nil {
				return fmt.Errorf("payment repo: update: %w", perr)
			}
			return drainEvents(ctx, tx, tenantID, toAny(p.PullEvents()))
		})
}

func paymentLookupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return payment.ErrNotFound
	}
	return fmt.Errorf("payment repo: get: %w", err)
}

func rowToPayment(row db.GetSupplierPaymentByIDRow) (*payment.Payment, error) {
	return payment.UnmarshalFromDB(payment.Snapshot{
		ID: payment.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		NumberSeq: row.NumberSeq, SupplierID: pgconv.UUIDFromPg(row.SupplierID).String(), AmountPaise: row.AmountPaise,
		Method: payment.Method(row.Method), Reference: row.Reference, PaidOn: pgconv.TimeFromPgDate(row.PaidOn),
		OnAccount: row.OnAccountPaise, Version: row.Version, CreatedAt: pgconv.TimeFromPg(row.CreatedAt),
		CreatedBy:   creditapplication.Author{MembershipID: membership.ID(optionalID(row.CreatedByMembershipID)), OperatorPersonID: optionalID(row.OperatorPersonID)},
		CancelledAt: pgconv.TimePtrFromPg(row.CancelledAt), CancelReason: row.CancelReason,
		CancelledBy: creditapplication.Author{MembershipID: optionalMembership(row.CancelledByMembershipID), OperatorPersonID: optionalID(row.CancelledByOperatorPersonID)},
	}), nil
}
