//go:build integration

package pgtest

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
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
	unlockErr := queries(s.conn).UnlockAllSession(ctx)
	err = errors.Join(unlockErr, s.conn.Close(ctx))
	s.conn, s.clones = nil, nil
	return db.Name, err
}

// Isolate gives s template, build and clone names of its own, so a harness test neither prunes,
// counts nor collides with the real ones.
func (s *Server) Isolate(ns string) *Server { s.ns = ns; return s }

// CountTemplates is how many templates s's server holds under s's names.
func (s *Server) CountTemplates() (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	templates, err := s.listTemplates(ctx, s.conn)
	return len(templates), err
}

// DropNamespace drops every database and role whose name starts with ns.
// shortcut: a killed harness test leaves them behind; `task testdb:reset` clears them.
func DropNamespace(ns string) error {
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	s := NewServer()
	if err := s.start(ctx); err != nil {
		return err
	}
	databases, err := databaseNames(ctx, s.conn, ns)
	errs := []error{err}
	for _, name := range databases {
		// A template cannot be dropped until it stops being one; a clone does not mind the statement.
		errs = append(errs, typed(s.conn, phName, quoteName(name)).RetireTemplate(ctx), dropDatabase(ctx, s.conn, name))
	}
	roles, err := roleNames(ctx, s.conn, ns)
	errs = append(errs, err)
	for _, role := range roles {
		errs = append(errs, dropRole(ctx, s.conn, role))
	}
	return errors.Join(append(errs, s.Close())...)
}

// CreateRole makes a login role on the server dsn names, as the application role is made.
func CreateRole(ctx context.Context, dsn, name string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	return typed(conn, phName, quoteName(name), phPassword, quoteLiteral(appRolePasswd)).CreateAppRole(ctx)
}

// RecordStart marks now as the start of t, as the [Container] does when it clones the test's database,
// for a test that holds its own owner connection.
func RecordStart(t testing.TB, owner OwnerDB) { recordStartAs(t, t.Name(), owner) }
