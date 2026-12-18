package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
)

// SagaStallPG counts Purchase's stalled saga records for the worker's leadkart.saga.stalled gauge: goods
// receipts and goods-return debit notes still pending past the cutoff. It reads every company at once, under
// TxScopePlatform (the gauge has no company), and only Purchase's own tables.
type SagaStallPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewSagaStallPG wires the counter.
func NewSagaStallPG(pool *pgxpool.Pool, tx *pg.Transactor) *SagaStallPG {
	return &SagaStallPG{tx: tx, q: db.New(pool)}
}

// CountStalledGoodsReceipts counts the receipts pending whose request was last sent at or before cutoff.
func (s *SagaStallPG) CountStalledGoodsReceipts(ctx context.Context, cutoff time.Time) (int64, error) {
	return s.count(ctx, "goods receipts", func(ctx context.Context, q *db.Queries) (int64, error) {
		return q.CountStalledGoodsReceipts(ctx, pgconv.PgRequiredTimestamp(cutoff))
	})
}

// CountStalledDebitNotes counts the goods-return notes pending whose request was last sent at or before cutoff.
func (s *SagaStallPG) CountStalledDebitNotes(ctx context.Context, cutoff time.Time) (int64, error) {
	return s.count(ctx, "debit notes", func(ctx context.Context, q *db.Queries) (int64, error) {
		return q.CountStalledDebitNotes(ctx, pgconv.PgRequiredTimestamp(cutoff))
	})
}

func (s *SagaStallPG) count(ctx context.Context, what string, read func(context.Context, *db.Queries) (int64, error)) (int64, error) {
	var n int64
	err := s.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		n, err = read(ctx, s.q.WithTx(tx))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("purchase saga stall: count stalled %s: %w", what, err)
	}
	return n, nil
}
