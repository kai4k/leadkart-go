// cancel_settlement_repository_pg.go — the pgx/sqlc-backed [cancelsettlement.Repository] (migration 20261215010001):
// how an order's cancel was settled, written once in the settlement's money transaction ([ErrNoTx] outside one) and read
// back on a redelivery and by the order read. Append-only: a settlement is never updated or deleted (20261215010002).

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
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
)

// pkOrderCancelSettlements is the key that gives an order's cancel one settlement.
const pkOrderCancelSettlements = "order_cancel_settlements_pkey"

// CancelSettlementRepository is the pgx/sqlc-backed [cancelsettlement.Repository].
type CancelSettlementRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewCancelSettlementRepository wires the repository.
func NewCancelSettlementRepository(pool *pgxpool.Pool, tx *pg.Transactor) *CancelSettlementRepository {
	return &CancelSettlementRepository{tx: tx, q: db.New(pool)}
}

var _ cancelsettlement.Repository = (*CancelSettlementRepository)(nil)

// Add satisfies [cancelsettlement.Repository]: one insert in the money transaction on ctx. A second settlement for one
// order is [cancelsettlement.ErrAlreadyRecorded].
func (r *CancelSettlementRepository) Add(ctx context.Context, s *cancelsettlement.Settlement) error {
	tid, oid, err := tenantAndID(s.TenantID(), s.OrderID().String())
	if err != nil {
		return err
	}
	by, err := parseIDField("created by", s.Author().MembershipID.String(), true)
	if err != nil {
		return err
	}
	operator, err := parseIDField("operator person id", s.Author().OperatorPersonID, true)
	if err != nil {
		return err
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	if err := r.q.WithTx(tx).InsertOrderCancelSettlement(ctx, db.InsertOrderCancelSettlementParams{TenantID: tid, OrderID: oid,
		Money: string(s.Money()), KeptPaise: s.KeptPaise(), RefundedPaise: s.RefundedPaise(), SettledAt: pgconv.PgRequiredTimestamp(s.SettledAt()),
		Outcome: string(s.Outcome()), FailureReason: string(s.FailureReason()), CreatedByMembershipID: by, OperatorPersonID: operator}); err != nil {
		if isUniqueViolation(err, pkOrderCancelSettlements) {
			return fmt.Errorf("cancel settlement repo: insert: %w: %w", cancelsettlement.ErrAlreadyRecorded, err)
		}
		return fmt.Errorf("cancel settlement repo: insert: %w", err)
	}
	return nil
}

// GetByID satisfies [cancelsettlement.Repository]: the settlement of the order's cancel, or
// [cancelsettlement.ErrNotFound]. Joins a surrounding transaction.
func (r *CancelSettlementRepository) GetByID(ctx context.Context, tenantID tenant.ID, orderID cancelsettlement.ID) (*cancelsettlement.Settlement, error) {
	tid, oid, err := tenantAndID(tenantID, orderID.String())
	if err != nil {
		return nil, cancelsettlement.ErrNotFound
	}
	var out *cancelsettlement.Settlement
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetOrderCancelSettlement(ctx, db.GetOrderCancelSettlementParams{TenantID: tid, OrderID: oid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return cancelsettlement.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("cancel settlement repo: get: %w", qerr)
		}
		out = cancelsettlement.UnmarshalFromDB(cancelsettlement.Snapshot{TenantID: tenantID, OrderID: orderID,
			Money: cancelsettlement.Money(row.Money), KeptPaise: row.KeptPaise, RefundedPaise: row.RefundedPaise,
			SettledAt: pgconv.TimeFromPg(row.SettledAt), Outcome: cancelsettlement.Outcome(row.Outcome),
			FailureReason: cancelsettlement.FailureReason(row.FailureReason),
			Author: creditapplication.Author{MembershipID: membership.ID(optionalID(row.CreatedByMembershipID)),
				OperatorPersonID: optionalID(row.OperatorPersonID)}})
		return nil
	})
	return out, err
}
