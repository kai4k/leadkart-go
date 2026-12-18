package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// DoNotContactRepository is the pgx/sqlc implementation of [donotcontact.Repository]: the register keyed by the canonical
// mobile. Platform-only table; every write runs under TxScopePlatform and takes the number's advisory lock (the lock every
// writer of the number takes, see [MobileRegistry]) before it reads the row.
type DoNotContactRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewDoNotContactRepository wires the repository.
func NewDoNotContactRepository(pool *pgxpool.Pool, tx *pg.Transactor) *DoNotContactRepository {
	return &DoNotContactRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var _ donotcontact.Repository = (*DoNotContactRepository)(nil)

// GetByID implements [donotcontact.Repository]. It honours any transaction in ctx; without one it reads in its own platform
// transaction (the table is platform-only).
func (r *DoNotContactRepository) GetByID(ctx context.Context, id donotcontact.ID) (*donotcontact.Number, error) {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return loadNumber(ctx, r.q.WithTx(tx), id.String())
	}
	var n *donotcontact.Number
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) (err error) {
		n, err = loadNumber(ctx, r.q.WithTx(tx), id.String())
		return err
	})
	return n, err
}

// UpdateByID implements [donotcontact.Repository].
func (r *DoNotContactRepository) UpdateByID(ctx context.Context, id donotcontact.ID, updateFn func(*donotcontact.Number) (bool, error)) error {
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if err := q.LockMobile(ctx, id.String()); err != nil {
			return fmt.Errorf("do not contact repo: lock mobile: %w", err)
		}
		n, err := loadNumber(ctx, q, id.String())
		if err != nil {
			return err
		}
		persist, err := updateFn(n)
		if err != nil || !persist {
			return err
		}
		by, err := uuid.Parse(n.By().String())
		if err != nil {
			return fmt.Errorf("do not contact repo: parse by: %w", err)
		}
		if err := q.UpsertDoNotContactNumber(ctx, db.UpsertDoNotContactNumberParams{
			MobileE164: id.String(), Marked: n.On(), Reason: n.Reason(), Version: n.Version(), SetBy: pgconv.PgUUID(by), SetAt: pgconv.PgRequiredTimestamp(n.At()),
		}); err != nil {
			return fmt.Errorf("do not contact repo: upsert: %w", err)
		}
		return drainNumberEventsToOutbox(ctx, tx, n)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, run)
}

func loadNumber(ctx context.Context, q *db.Queries, mobile string) (*donotcontact.Number, error) {
	rows, err := q.FindDoNotContactNumber(ctx, mobile)
	if err != nil {
		return nil, fmt.Errorf("do not contact repo: get: %w", err)
	}
	if len(rows) == 0 { // a number never marked has no row
		return donotcontact.New(donotcontact.ID(mobile))
	}
	row := rows[0]
	return donotcontact.UnmarshalFromDB(donotcontact.Snapshot{
		ID: donotcontact.ID(row.MobileE164), On: row.Marked, Reason: row.Reason, Version: row.Version,
		By: unverifiedcontact.MembershipID(uuidStringIfValid(row.SetBy)), At: pgconv.TimeFromPg(row.SetAt),
	}), nil
}

// drainNumberEventsToOutbox maps the entry's events and writes them to the outbox (platform-scoped: tenant_id = uuid.Nil).
func drainNumberEventsToOutbox(ctx context.Context, tx pgx.Tx, n *donotcontact.Number) error {
	evs := n.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	return drainEventsToOutbox(ctx, tx, uuid.Nil, asAny)
}
