// token_answer_repository_pg.go — the pgx/sqlc-backed [tokenanswer.Repository] (migration 20261215010007): the order's
// answer to each token receipt, written once in the order's transaction ([ErrNoTx] outside one) and read back on a
// redelivery. Append-only: an answer is never updated or deleted.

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
	"github.com/leadkart/leadkart-go/internal/orders/domain/tokenanswer"
)

// pkOrderAnswers is the key that gives a receipt one answer.
const pkOrderAnswers = "order_token_answers_pkey"

// TokenAnswerRepository is the pgx/sqlc-backed [tokenanswer.Repository].
type TokenAnswerRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewTokenAnswerRepository wires the repository.
func NewTokenAnswerRepository(pool *pgxpool.Pool, tx *pg.Transactor) *TokenAnswerRepository {
	return &TokenAnswerRepository{tx: tx, q: db.New(pool)}
}

var _ tokenanswer.Repository = (*TokenAnswerRepository)(nil)

// Add satisfies [tokenanswer.Repository]: one insert in the order's transaction on ctx. A second answer to one receipt
// is [tokenanswer.ErrAlreadyAnswered].
func (r *TokenAnswerRepository) Add(ctx context.Context, a *tokenanswer.Answer) error {
	tid, rid, err := tenantAndID(a.TenantID(), a.ReceiptID().String())
	if err != nil {
		return err
	}
	oid, err := pgconv.ParseUUID("order id", a.OrderID())
	if err != nil {
		return err
	}
	by, err := pgconv.ParseUUID("created by membership id", a.By().String())
	if err != nil {
		return err
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	if err := r.q.WithTx(tx).InsertTokenAnswer(ctx, db.InsertTokenAnswerParams{TenantID: tid, ReceiptID: rid, OrderID: oid,
		Outcome: string(a.Outcome()), Reason: string(a.Reason()), AnsweredAt: pgconv.PgRequiredTimestamp(a.AnsweredAt()),
		CreatedByMembershipID: by}); err != nil {
		if isUniqueViolation(err, pkOrderAnswers) {
			return fmt.Errorf("token answer repo: insert: %w: %w", tokenanswer.ErrAlreadyAnswered, err)
		}
		return fmt.Errorf("token answer repo: insert: %w", err)
	}
	return nil
}

// GetByID satisfies [tokenanswer.Repository]: the answer to the receipt, or [tokenanswer.ErrNotFound]. Joins a
// surrounding transaction.
func (r *TokenAnswerRepository) GetByID(ctx context.Context, tenantID tenant.ID, receiptID tokenanswer.ID) (*tokenanswer.Answer, error) {
	tid, rid, err := tenantAndID(tenantID, receiptID.String())
	if err != nil {
		return nil, tokenanswer.ErrNotFound
	}
	var out *tokenanswer.Answer
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetTokenAnswer(ctx, db.GetTokenAnswerParams{TenantID: tid, ReceiptID: rid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return tokenanswer.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("token answer repo: get: %w", qerr)
		}
		out = tokenanswer.UnmarshalFromDB(tokenanswer.Snapshot{ReceiptID: receiptID, TenantID: tenantID,
			OrderID: pgconv.UUIDFromPg(row.OrderID).String(), Outcome: tokenanswer.Outcome(row.Outcome), Reason: tokenanswer.Reason(row.Reason),
			AnsweredAt: pgconv.TimeFromPg(row.AnsweredAt), By: membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String())})
		return nil
	})
	return out, err
}
