//go:build integration

package pgtest

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	lockPollEvery = 10 * time.Millisecond
	lockWaitLimit = 30 * time.Second
)

// WaitUntilBlocked returns once some backend whose current statement matches queryLike (a SQL LIKE
// pattern) is waiting on a lock, as pg_stat_activity reports it. It is how a lock test knows the
// second writer is really queued behind the first, instead of guessing with a sleep: the wait ends
// the instant the fact is true, and fails (it never returns nil) when it never becomes true within
// [lockWaitLimit] or ctx ends. ownerDSN is any connection allowed to read pg_stat_activity.
func WaitUntilBlocked(ctx context.Context, ownerDSN, queryLike string) error {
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
		var waiting bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND pid <> pg_backend_pid() AND query LIKE $1)`, queryLike).Scan(&waiting); err != nil {
			return fmt.Errorf("pgtest: read pg_stat_activity: %w", err)
		}
		if waiting {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("pgtest: no backend matching %q ever waited on a lock: %w", queryLike, ctx.Err())
		case <-tick.C:
		}
	}
}
