package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
)

// SagaStallPG counts the dispatch saga's stalled notes for the worker's leadkart.saga.stalled gauge: notes still
// dispatching past the cutoff. It reads every company at once, under TxScopePlatform (the gauge has no company),
// and only Dispatch's own table.
type SagaStallPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewSagaStallPG wires the counter.
func NewSagaStallPG(pool *pgxpool.Pool, tx *pg.Transactor) *SagaStallPG {
	return &SagaStallPG{tx: tx, q: db.New(pool)}
}

// CountStalledDispatches counts the notes dispatching whose request was last sent at or before cutoff.
func (s *SagaStallPG) CountStalledDispatches(ctx context.Context, cutoff time.Time) (int64, error) {
	var n int64
	err := s.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		n, err = s.q.WithTx(tx).CountStalledDispatches(ctx, pgconv.PgRequiredTimestamp(cutoff))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("dispatch saga stall: count stalled dispatches: %w", err)
	}
	return n, nil
}
