//go:build integration

// arch-test:raw-sql-reason — reads pg_stat_activity to prove a writer actually queued behind a lock.
// That is a read of the server's own state; no generated query expresses it.
package pgtest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	lockPollEvery = 10 * time.Millisecond
	// lockWaitLimit is a hang guard, not a speed bound: a writer that queues does so at once, and
	// only a writer that never queues (or a wrong pattern) reaches it.
	lockWaitLimit = 30 * time.Second
)

// ErrWriterProceeded is [RequireQueued]'s answer when the second writer went through while the holder
// was open: nothing made it wait, so the lock under test is missing.
var ErrWriterProceeded = errors.New("pgtest: the second writer went through while the holder was open")

// RequireQueued is how a lock test proves its second writer waits for the first, instead of
// guessing with a sleep or a deadline. It returns nil once a backend whose current statement matches
// queryLike (a SQL LIKE pattern) is waiting on a lock that holder holds, as Postgres reports it
// (pg_blocking_pids). holder is the first writer's backend pid: tx.Conn().PgConn().PID() of the
// transaction that holds the lock.
//
// It fails with [ErrWriterProceeded] when proceeded closes first, and otherwise when ctx ends or
// nothing queued behind holder within [lockWaitLimit]. A writer of another test that runs the same
// statement behind another holder never satisfies it. ownerDSN is any connection allowed to read
// pg_stat_activity.
func RequireQueued(ctx context.Context, ownerDSN, queryLike string, holder uint32, proceeded <-chan struct{}) error {
	ctx, cancel := context.WithTimeout(ctx, lockWaitLimit)
	defer cancel()
	conn, err := pgx.Connect(ctx, ownerDSN)
	if err != nil {
		return fmt.Errorf("pgtest: connect to watch locks: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	tick := time.NewTicker(lockPollEvery)
	defer tick.Stop()
	for {
		select {
		case <-proceeded:
			return ErrWriterProceeded
		default:
		}
		queued, err := queuedBehind(ctx, conn, queryLike, holder)
		if err != nil {
			return err
		}
		if queued {
			return nil
		}
		select {
		case <-proceeded:
			return ErrWriterProceeded
		case <-ctx.Done():
			return fmt.Errorf("pgtest: no backend matching %q ever queued behind pid %d: %w", queryLike, holder, ctx.Err())
		case <-tick.C:
		}
	}
}

// queuedBehind is one look at Postgres: whether a backend whose current statement matches queryLike
// waits on a lock that holder holds.
func queuedBehind(ctx context.Context, conn *pgx.Conn, queryLike string, holder uint32) (bool, error) {
	var queued bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND query LIKE $1 AND $2::int = ANY (pg_blocking_pids(pid)))`,
		queryLike, int64(holder)).Scan(&queued); err != nil {
		return false, fmt.Errorf("pgtest: read pg_stat_activity: %w", err)
	}
	return queued, nil
}
