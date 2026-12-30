//go:build integration

// arch-test:no-timeout-needed — t.Context() against the package's own container, whose startup is bounded in RunMain.

package pgtest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// lockTx opens a transaction on its own owner connection and takes the advisory lock key in it,
// with marker in the statement text (the queryLike RequireQueued matches).
func lockTx(t *testing.T, key int64, marker string) pgx.Tx {
	t.Helper()
	tx := beginOwnerTx(t)
	if _, err := tx.Exec(t.Context(), markedLock(t, marker), key); err != nil {
		t.Fatalf("lock %d: %v", key, err)
	}
	return tx
}

// markedLock is the shipped advisory-lock statement (pgtest's sqlc file) with marker as a leading comment: the text
// RequireQueued matches in pg_stat_activity.
func markedLock(t testing.TB, marker string) string {
	t.Helper()
	return "/* " + marker + " */ " + pgtest.ShippedStatement(t, "sql/filler_rows_test_queries.sql", "LockAdvisoryXact").SQL
}

func ownerConn(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) }) // arch-test:context-background — close after the test context is canceled
	return conn
}

func beginOwnerTx(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := ownerConn(t).Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) }) // arch-test:context-background — roll back after the test context is canceled
	return tx
}

// queueBehind starts a transaction that takes key in the background (it queues while key is held)
// and returns a channel closed once that lock call has returned.
func queueBehind(t *testing.T, key int64, marker string) <-chan struct{} {
	t.Helper()
	tx := beginOwnerTx(t)
	proceeded := make(chan struct{})
	// A failed test ends with the writer still queued: the canceled test context ends its wait, and
	// its connection is rolled back and closed only after that (cleanups run last-first).
	t.Cleanup(func() { <-proceeded })
	lock := markedLock(t, marker)
	go func() {
		defer close(proceeded)
		_, _ = tx.Exec(t.Context(), lock, key)
	}()
	return proceeded
}

func pid(tx pgx.Tx) uint32 { return tx.Conn().PgConn().PID() }

// A writer queued behind the holder is reported, and only once it really waits there.
func TestRequireQueued_ReportsTheWriterQueuedBehindTheHolder(t *testing.T) {
	t.Parallel()
	key, marker := int64(7_100_001), "rq-"+uuid.NewString()
	holder := lockTx(t, key, "rq-holder")
	proceeded := queueBehind(t, key, marker)
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%"+marker+"%", pid(holder), proceeded); err != nil {
		t.Fatalf("the writer queued behind the holder was not reported: %v", err)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("commit holder: %v", err)
	}
	<-proceeded // the queued writer gets the lock once the holder commits
}

// A writer that matches the statement but waits behind ANOTHER holder is not this holder's queue:
// matching by statement text alone let any same-statement waiter of a parallel test satisfy a
// lock proof.
func TestRequireQueued_IgnoresAWriterQueuedBehindAnotherHolder(t *testing.T) {
	t.Parallel()
	marker := "rq-" + uuid.NewString()
	ours := lockTx(t, 7_100_002, "rq-ours")
	theirs := lockTx(t, 7_100_003, "rq-theirs")
	proceeded := queueBehind(t, 7_100_003, marker)
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%"+marker+"%", pid(theirs), proceeded); err != nil {
		t.Fatalf("the writer never queued behind its own holder: %v", err)
	}
	// One look, no deadline: the writer is queued behind theirs (proved just above) and stays there
	// until theirs commits, so both probes see the same moment, and the first shows the probe can see it.
	watch := ownerConn(t)
	if queued, err := pgtest.QueuedBehind(t.Context(), watch, "%"+marker+"%", pid(theirs)); err != nil || !queued {
		t.Fatalf("one probe did not see the writer queued behind its own holder (queued %v): %v", queued, err)
	}
	if queued, err := pgtest.QueuedBehind(t.Context(), watch, "%"+marker+"%", pid(ours)); err != nil || queued {
		t.Fatalf("a writer queued behind another holder was reported as queued behind ours (queued %v): %v", queued, err)
	}
	if err := theirs.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	<-proceeded
}

// A writer that goes through while the holder is open is reported as such, not waited for.
func TestRequireQueued_FailsWhenTheWriterProceeds(t *testing.T) {
	t.Parallel()
	marker := "rq-" + uuid.NewString()
	holder := lockTx(t, 7_100_004, "rq-holder")
	proceeded := queueBehind(t, 7_100_005, marker) // another key: nothing blocks it
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%"+marker+"%", pid(holder), proceeded); !errors.Is(err, pgtest.ErrWriterProceeded) {
		t.Fatalf("a writer that took its lock at once: got %v, want %v", err, pgtest.ErrWriterProceeded)
	}
}
