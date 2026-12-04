//go:build integration

// arch-test:no-timeout-needed — t.Context() against the package's own container, whose startup is bounded in RunMain.
// arch-test:raw-sql-justified — takes advisory locks on owner connections: the lock waits under test.

package pgtest_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// lockTx opens a transaction on its own owner connection and takes the advisory lock key in it,
// with marker in the statement text (the queryLike RequireQueued matches).
func lockTx(t *testing.T, key int64, marker string) pgx.Tx {
	t.Helper()
	tx := beginOwnerTx(t)
	if _, err := tx.Exec(t.Context(), "SELECT /* "+marker+" */ pg_advisory_xact_lock($1)", key); err != nil {
		t.Fatalf("lock %d: %v", key, err)
	}
	return tx
}

func beginOwnerTx(t *testing.T) pgx.Tx {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) }) // arch-test:context-background — close after the test context is canceled
	tx, err := conn.Begin(t.Context())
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
	go func() {
		defer close(proceeded)
		_, _ = tx.Exec(t.Context(), "SELECT /* "+marker+" */ pg_advisory_xact_lock($1)", key)
	}()
	return proceeded
}

func pid(tx pgx.Tx) uint32 { return tx.Conn().PgConn().PID() }

// A writer queued behind the holder is reported, and only once it really waits there.
func TestRequireQueued_ReportsTheWriterQueuedBehindTheHolder(t *testing.T) {
	key, marker := int64(7_100_001), "rq-"+uuid.NewString()
	holder := lockTx(t, key, "rq-holder")
	proceeded := queueBehind(t, key, marker)
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(), "%"+marker+"%", pid(holder), proceeded); err != nil {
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
	marker := "rq-" + uuid.NewString()
	ours := lockTx(t, 7_100_002, "rq-ours")
	theirs := lockTx(t, 7_100_003, "rq-theirs")
	proceeded := queueBehind(t, 7_100_003, marker)
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(), "%"+marker+"%", pid(theirs), proceeded); err != nil {
		t.Fatalf("the writer never queued behind its own holder: %v", err)
	}
	// A negative check: the deadline only ends the wait for a report that must never come.
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if err := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(), "%"+marker+"%", pid(ours), proceeded); err == nil {
		t.Fatal("a writer queued behind another holder was reported as queued behind ours")
	}
	if err := theirs.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	<-proceeded
}

// A writer that goes through while the holder is open is reported as such, not waited for.
func TestRequireQueued_FailsWhenTheWriterProceeds(t *testing.T) {
	marker := "rq-" + uuid.NewString()
	holder := lockTx(t, 7_100_004, "rq-holder")
	proceeded := queueBehind(t, 7_100_005, marker) // another key: nothing blocks it
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(), "%"+marker+"%", pid(holder), proceeded); err == nil {
		t.Fatal("a writer that took its lock at once was reported as queued")
	}
}
