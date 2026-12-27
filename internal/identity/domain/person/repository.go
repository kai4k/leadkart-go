package person

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/errs"
)

// ErrNotFound is returned by Repository read methods when no matching row exists.
var ErrNotFound = errs.New(errs.KindNotFound, "person", "person not found")

// ErrEmailTaken is returned by Repository.Add, and by Repository.UpdateByID for
// an email change, when another Person already holds the email. Email is
// globally unique per `database.md` canon.
var ErrEmailTaken = errs.New(errs.KindAlreadyExists, "person", "email already taken")

// Repository persists Person aggregates.
//
// Person is NOT tenant-scoped — the underlying table has no RLS.
// Cross-tenant lookups go through dedicated paths: this repo's
// GetByEmail handles single-Person resolution; the login flow uses
// [command.AuthRouter] (postgres impl
// `internal/identity/adapters/auth_router_pg.go`) which JOINs
// persons + tenant_memberships in one indexed roundtrip — current
// canon per Brandur Leach / DHH "Postgres scales further than you
// think." Earlier comments in this codebase referenced an
// "auth_routing index" as a future denormalised table; that
// 2014-era escalation is no longer the canon, the JOIN is.
type Repository interface {
	// Add persists a brand-new Person from [New]. Returns [ErrEmailTaken]
	// on duplicate email (DB unique constraint surfaces as this typed error).
	Add(ctx context.Context, p *Person) error

	// AddMany persists brand-new Persons (a bulk import's chunk, [NewAwaitingActivation]) in one
	// multi-row statement, in the caller's unit of work, and drains their events (an imported
	// person has none). Returns [ErrEmailTaken] (and writes nothing) when any email is already
	// held.
	AddMany(ctx context.Context, ps []*Person) error

	// UpdateByID loads, mutates via updateFn, persists, drains events.
	// Per ADR 0004 + TDL Sep 2024 UpdateFn pattern. updateFn returns
	// (true, nil) to commit; (false, nil) for no-op; (_, err) to rollback.
	UpdateByID(ctx context.Context, id ID, updateFn func(*Person) (bool, error)) error

	// GetByIDExclusive returns the Person under a row lock held until the caller's
	// transaction ends, against every other writer of the person and against a new
	// membership of theirs (it waits for one that is being written). Must run inside a
	// unit of work; returns [ErrNotFound] when missing.
	GetByIDExclusive(ctx context.Context, id ID) (*Person, error)

	// GetByIDForKeyShare returns the Person under the lock a foreign key to them takes,
	// held until the caller's transaction ends: other writers go on,
	// [Repository.GetByIDExclusive] waits. Must run inside a unit of work; returns
	// [ErrNotFound] when missing.
	GetByIDForKeyShare(ctx context.Context, id ID) (*Person, error)

	// GetByIDForShare returns the Person read under a row SHARE lock (it waits for
	// a password writer that is committing and blocks a writer that starts later
	// until the caller's transaction ends). The login's session insert uses it to
	// confirm the credential it verified is still the stored one. Must run inside a
	// unit of work to mean anything; returns [ErrNotFound] when missing.
	GetByIDForShare(ctx context.Context, id ID) (*Person, error)

	// GetByID returns the Person or [ErrNotFound]. Read-only path.
	GetByID(ctx context.Context, id ID) (*Person, error)

	// GetByIDs is the batched form for hydration sweeps (e.g. list-users
	// rendering N memberships → N persons in ONE query instead of N).
	// Replaces the per-loop GetByID N+1 pattern per Brandur "What I
	// learned running Postgres at scale" + the project's runtime
	// QueryCounter gate in [pg.QueryCounter].
	//
	// Returns a map[ID]*Person keyed by the input ID (NOT in input order
	// — caller iterates the originating Membership slice + does its own
	// composition). Missing IDs are simply absent from the map; this is
	// NOT an error condition (race-with-soft-delete is possible). Pass
	// an empty slice → returns an empty map.
	GetByIDs(ctx context.Context, ids []ID) (map[ID]*Person, error)

	// GetByEmail returns the Person by globally-unique email or [ErrNotFound].
	// Used by login and by the email-change uniqueness checks.
	GetByEmail(ctx context.Context, e email.Address) (*Person, error)

	// GetManyByEmail returns the Persons holding any of the emails, in no particular order; an
	// email nobody holds is absent (not an error). Inside a unit of work the rows are read FOR
	// KEY SHARE, so a person the bulk import joins keeps their address and stays until it ends,
	// while every other writer of the person (FOR NO KEY UPDATE) goes on.
	GetManyByEmail(ctx context.Context, es []email.Address) ([]*Person, error)
}

// StampEvictor drops a person's cached security stamp. The person repository
// calls it after a committed write that rotated the stamp; the stamp cache
// implements it.
type StampEvictor interface {
	Invalidate(ctx context.Context, id ID) error
}
