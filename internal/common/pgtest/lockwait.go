//go:build integration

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

// RequireQueued is how a lock test proves its second writer waits for the first, instead of
// guessing with a sleep or a deadline. It returns nil once a backend whose current statement matches
// queryLike (a SQL LIKE pattern) is waiting on a lock that holder holds, as Postgres reports it
// (pg_blocking_pids). holder is the first writer's backend pid: tx.Conn().PgConn().PID() of the
// transaction that holds the lock.
//
// It fails when proceeded closes first (the second writer went through while the holder was open:
// no lock), when ctx ends, or when nothing queued behind holder within [lockWaitLimit]. A writer of
// another test that runs the same statement behind another holder never satisfies it. ownerDSN is
// any connection allowed to read pg_stat_activity.
func RequireQueued(ctx context.Context, ownerDSN, queryLike string, holder uint32, proceeded <-chan struct{}) error {
	ctx, cancel := context.WithTimeout(ctx, lockWaitLimit)
	defer cancel()
	conn, err := pgx.Connect(ctx, ownerDSN)
	if err != nil {
		return fmt.Errorf("pgtest: connect to watch locks: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	errProceeded := errors.New("pgtest: the second writer went through while the holder was open")
	tick := time.NewTicker(lockPollEvery)
	defer tick.Stop()
	for {
		select {
		case <-proceeded:
			return errProceeded
		default:
		}
		var queued bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND query LIKE $1 AND $2::int = ANY (pg_blocking_pids(pid)))`,
			queryLike, int64(holder)).Scan(&queued); err != nil {
			return fmt.Errorf("pgtest: read pg_stat_activity: %w", err)
		}
		if queued {
			return nil
		}
		select {
		case <-proceeded:
			return errProceeded
		case <-ctx.Done():
			return fmt.Errorf("pgtest: no backend matching %q ever queued behind pid %d: %w", queryLike, holder, ctx.Err())
		case <-tick.C:
		}
	}
}
