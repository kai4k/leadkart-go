//go:build integration

// arch-test:raw-sql-reason — releases the run lock, as a killed run would.

package pgtest

import (
	"context"
	"errors"
	"testing"
)

// QueuedBehind exposes one probe of [RequireQueued] to the package's tests: a negative check that
// must not wait out a deadline asks once, at a moment the test has already proved.
var QueuedBehind = queuedBehind

// CheckSortGateRow exposes one row of [SortGate] to the package's tests, so a recorder can prove the
// gate reports what it must refuse.
var CheckSortGateRow = checkSortGateRow

// ClaimFinding exposes the check [Seeded] makes of whose statistics a table holds.
var ClaimFinding = claimFinding

// CheckMinRows exposes the row-count check of [SortGate] to the package's tests.
var CheckMinRows = checkMinRows

// ResetSession exposes the pool's release hook, so a test can prove it ends a transaction a released
// connection was left inside.
var ResetSession = resetSession

// MaxTemplates is how many migrated templates a permanent server keeps.
const MaxTemplates = maxTemplates

// URL starts the server and returns its maintenance database URL.
func (s *Server) URL() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	err := s.start(ctx)
	return s.url, err
}

// Abandon leaves a clone behind and drops the run's locks, as a killed test binary does.
func (s *Server) Abandon() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	db, err := s.clone(ctx)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, unlockErr := s.conn.Exec(ctx, "SELECT pg_advisory_unlock_all()")
	err = errors.Join(unlockErr, s.conn.Close(ctx))
	s.conn, s.clones = nil, nil
	return db.Name, err
}

// StartEmpty reports whether the server may hand out an empty database.
func (s *Server) StartEmpty() error {
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	return s.startOwn(ctx)
}

// RecordStart marks now as the start of t, as the [Container] does when it clones the test's database,
// for a test that holds its own owner connection.
func RecordStart(t testing.TB, owner OwnerDB) { recordStartAs(t, t.Name(), owner) }
