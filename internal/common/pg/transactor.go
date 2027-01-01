package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// TxScope describes how a transaction should bind tenant context.
type TxScope int

const (
	// TxScopeTenant binds the request's tenant to app.tenant_id GUC and
	// keeps app.is_platform = false. The default for in-tenant flows.
	TxScopeTenant TxScope = iota

	// TxScopePlatform sets app.is_platform = true for the duration of
	// the transaction, bypassing RLS. Reserved for outbox forwarder,
	// cross-tenant maintenance, and bootstrap paths.
	TxScopePlatform
)

// Transactor wraps a pgxpool with the TDL UpdateFn pattern (Sep 2024 +
// Wild Workouts canon): every state-changing flow is a closure executed
// inside a transaction. The transactor owns BeginTx + commit/rollback +
// tenant-GUC binding so domain code never thinks about tx mechanics.
//
// Usage:
//
//	err := tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context, q pgx.Tx) error {
//	    // run sqlc queries against q
//	    return nil
//	})
//
// Per ADR 0004: repository.UpdateByID composes WithinTx with load → mutate
// → persist → outbox in a single closure.
type Transactor struct {
	pool *pgxpool.Pool
}

// NewTransactor wraps a pgxpool. Pool ownership stays with the caller —
// the transactor does not Close it.
func NewTransactor(pool *pgxpool.Pool) *Transactor {
	return &Transactor{pool: pool}
}

// Pool is the pool the transactor wraps, for a composition-root builder that constructs repositories
// from the same pool and transactor without naming the driver type. COMPOSITION ROOT ONLY: cmd wiring
// and the bridge builders call it; a module's app, domain and ports never do (arch gate
// TestArch_TransactorPoolIsForTheCompositionRoot).
func (t *Transactor) Pool() *pgxpool.Pool { return t.pool }

// WithinTxPgx opens a transaction, binds tenant context per scope,
// runs fn, and commits if fn returns nil (rolls back otherwise). If
// fn returns a non-nil error, the rollback error is intentionally
// discarded — the returned error is the original failure.
//
// Default isolation is pgx default (READ COMMITTED). Repositories that
// need REPEATABLE READ or SERIALIZABLE wrap WithinTxPgx with their own
// retry loop on `40001` serialization failures.
//
// WithinTxPgx is the LOW-LEVEL adapter-facing primitive — the fn
// closure receives the pgx.Tx directly. App-layer handlers depend on
// [UnitOfWork] instead (see uow.go); UnitOfWork.WithinTx is the
// boundary-clean variant that propagates the tx through ctx so the
// handler never imports pgx.
func (t *Transactor) WithinTxPgx(
	ctx context.Context,
	scope TxScope,
	fn func(ctx context.Context, tx pgx.Tx) error,
) error {
	return t.withinTxPgxOpts(ctx, scope, pgx.TxOptions{}, fn)
}

// withinTxPgxOpts is [Transactor.WithinTxPgx] with the transaction's options (isolation, access mode).
func (t *Transactor) withinTxPgxOpts(
	ctx context.Context,
	scope TxScope,
	opts pgx.TxOptions,
	fn func(ctx context.Context, tx pgx.Tx) error,
) error {
	tx, err := t.pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("pg: begin tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			// Rollback errors are best-effort — the original error from fn
			// (or commit) is what the caller cares about.
			_ = tx.Rollback(ctx)
		}
	}()

	if err := bindScope(ctx, tx, scope); err != nil {
		return err
	}
	if err := setAuthorOnTx(ctx, tx); err != nil {
		return err
	}

	hooks := &commitHooks{}
	if err := fn(withCommitHooks(ctx, hooks), tx); err != nil {
		return err
	}

	claimed, err := claimCommand(ctx, tx)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("pg: commit tx: %w", err)
	}
	committed = true
	claimed()
	hooks.run(ctx)
	return nil
}

func bindScope(ctx context.Context, tx pgx.Tx, scope TxScope) error {
	switch scope {
	case TxScopeTenant:
		return SetTenantOnTx(ctx, tx)
	case TxScopePlatform:
		return SetPlatformOnTx(ctx, tx)
	default:
		return errors.New("pg: unknown TxScope")
	}
}

// WithinTxPgxTenant is the TDL-canon variant of [WithinTxPgx] for the
// tenant scope. tenantID is an EXPLICIT parameter — the adapter passes
// it (extracted from the Repository method signature), not ctx-fished
// via tenancy.FromContext. ctx still flows for cancellation/deadline.
//
// Per ADR 0062: domain values belong in function signatures, not in
// context.Context. ctx-tenancy.WithID is no longer required upstream
// for adapters that have refactored to this entry point.
//
// Returns an error if tenantID is empty (fail-closed — callers needing
// cross-tenant access use TxScopePlatform via [WithinTxPgx]).
func (t *Transactor) WithinTxPgxTenant(
	ctx context.Context,
	tenantID tenancy.ID,
	fn func(ctx context.Context, tx pgx.Tx) error,
) error {
	return t.withinTenantTx(ctx, tenantID, SetTenantOnTxExplicit, fn)
}

// withinTenantTx opens a transaction, binds it with bind (the tenant, and what else the entry point
// sets for the transaction), runs fn and commits.
func (t *Transactor) withinTenantTx(
	ctx context.Context,
	tenantID tenancy.ID,
	bind func(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID) error,
	fn func(ctx context.Context, tx pgx.Tx) error,
) error {
	return t.withinTenantTxOpts(ctx, tenantID, pgx.TxOptions{}, bind, fn)
}

// withinTenantTxOpts is [Transactor.withinTenantTx] with the transaction's options (isolation, access mode).
func (t *Transactor) withinTenantTxOpts(
	ctx context.Context,
	tenantID tenancy.ID,
	opts pgx.TxOptions,
	bind func(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID) error,
	fn func(ctx context.Context, tx pgx.Tx) error,
) error {
	tx, err := t.pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("pg: begin tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	if err := bind(ctx, tx, tenantID); err != nil {
		return err
	}
	if err := setAuthorOnTx(ctx, tx); err != nil {
		return err
	}

	hooks := &commitHooks{}
	if err := fn(withCommitHooks(ctx, hooks), tx); err != nil {
		return err
	}

	claimed, err := claimCommand(ctx, tx)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("pg: commit tx: %w", err)
	}
	committed = true
	claimed()
	hooks.run(ctx)
	return nil
}

// ErrJoinTenantMismatch is returned by [Transactor.JoinTxPgxTenant] when the transaction in
// ctx was opened for a different tenant than the one asked for.
var ErrJoinTenantMismatch = errors.New("pg: ambient transaction is bound to a different tenant")

// ErrJoinUnscopedTx is returned by [Transactor.JoinTxPgxTenant] when the transaction in ctx
// carries no tenant scope (platform scope, or none recorded).
var ErrJoinUnscopedTx = errors.New("pg: ambient transaction has no tenant scope")

// JoinTxPgxTenant is [Transactor.WithinTxPgxTenant] for a READ that must take part in the
// transaction of its caller: when ctx carries one (the unit of work put it there) fn runs on
// it and nothing is begun or committed here; otherwise it opens a tenant transaction as
// WithinTxPgxTenant does. A read that always began its own transaction would take a second
// connection inside the caller's (not atomic with it, and a deadlock on a small pool), which is
// the trap ADR 0072 named and ADR 0086 Decision 9 keeps closed. A tx in ctx opened for another tenant, or without tenant scope, is
// refused with [ErrJoinTenantMismatch] / [ErrJoinUnscopedTx] rather than silently used.
func (t *Transactor) JoinTxPgxTenant(
	ctx context.Context,
	tenantID tenancy.ID,
	fn func(ctx context.Context, tx pgx.Tx) error,
) error {
	if tx, ok := TxFromContext(ctx); ok {
		sc, scoped := txScopeFromContext(ctx)
		switch {
		case !scoped:
			return ErrJoinUnscopedTx
		case sc.scope != TxScopeTenant:
			return ErrJoinUnscopedTx
		case sc.tenant != tenantID:
			return ErrJoinTenantMismatch
		}
		return fn(ctx, tx)
	}
	return t.WithinTxPgxTenant(ctx, tenantID, fn)
}

// ErrJoinNotPlatformTx is returned by [Transactor.JoinTxPgxPlatform] when the transaction in
// ctx was not opened with the platform scope.
var ErrJoinNotPlatformTx = errors.New("pg: ambient transaction is not platform-scoped")

// JoinTxPgxPlatform is [Transactor.JoinTxPgxTenant] for a cross-tenant READ: when ctx carries
// a transaction fn runs on it, and only when that transaction was opened with the platform
// scope (row-level security would otherwise confine the read to one tenant without a word);
// a tenant-scoped or unrecorded one is refused with [ErrJoinNotPlatformTx]. Without one it
// opens a platform-scoped transaction.
func (t *Transactor) JoinTxPgxPlatform(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := TxFromContext(ctx); ok {
		if sc, scoped := txScopeFromContext(ctx); !scoped || sc.scope != TxScopePlatform {
			return ErrJoinNotPlatformTx
		}
		return fn(ctx, tx)
	}
	return t.WithinTxPgx(ctx, TxScopePlatform, fn)
}

// JoinTxPgxTenantCustomPlans is [Transactor.JoinTxPgxTenant] for a list read whose statement
// carries optional filters as catch-all arms (`$n IS NULL OR col = $n`, `NOT $flag OR ...`): it
// also sets plan_cache_mode = force_custom_plan for the transaction only, in the same round trip
// that binds the tenant (one more statement when it joins its caller's transaction).
//
// Why custom plans (ADR-lite, review of f4b6c432, owner ruling (a)): pgx prepares every statement,
// and PostgreSQL may switch a prepared statement to its generic plan once the generic cost is at
// most the average custom cost. A generic plan cannot fold a catch-all arm away: each is estimated
// at 0.5% of the rows, the page collapses to an estimate of one row, and reading the company's rows
// through the tenant index and sorting them prices under the ordered walk (measured on orders: 271
// against 326). A custom plan sees the values, folds every neutral arm to a constant and uses the
// filter's own index (state, customer, due date). Opt-in per reader, never global: a statement
// without catch-all arms keeps the plan cache. Its plan gates plan the custom plan, the mode the
// reader ships.
func (t *Transactor) JoinTxPgxTenantCustomPlans(
	ctx context.Context,
	tenantID tenancy.ID,
	fn func(ctx context.Context, tx pgx.Tx) error,
) error {
	if _, ok := TxFromContext(ctx); ok {
		return t.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
			if err := SetCustomPlansOnTx(ctx, tx); err != nil {
				return err
			}
			return fn(ctx, tx)
		})
	}
	return t.withinTenantTx(ctx, tenantID, SetTenantAndCustomPlansOnTx, fn)
}

// TenantUnitOfWork is [UnitOfWork] for handlers that carry the tenant as an
// explicit value (ADR 0062) rather than in the context: the transaction binds
// that tenant's GUC and the closure's ctx carries the tx, so every adapter
// called with that ctx joins it. Concrete implementation is [*Transactor].
type TenantUnitOfWork interface {
	WithinTenantTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context) error) error
}

var _ TenantUnitOfWork = (*Transactor)(nil)

// WithinTenantTx implements [TenantUnitOfWork] over [Transactor.WithinTxPgxTenant].
func (t *Transactor) WithinTenantTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context) error) error {
	return t.WithinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(contextWithTxScope(contextWithTx(ctx, tx), txScope{scope: TxScopeTenant, tenant: tenantID}))
	})
}

// JoinTxPgxTenantSnapshot is [Transactor.JoinTxPgxTenantCustomPlans] for a LIST PAGE read in several statements (one
// per member, or per null segment): without a caller's transaction it opens a REPEATABLE READ, read-only one, so
// every statement of the page sees one snapshot. At READ COMMITTED each statement had its own, and a row moved
// between two of them was shown twice or never (lead reassigned between two members' reads). It cannot fail with a
// serialization error: a read-only transaction takes no write locks and REPEATABLE READ aborts only on writes. Joining
// a caller's transaction runs on it as it is (its isolation is the caller's).
func (t *Transactor) JoinTxPgxTenantSnapshot(
	ctx context.Context,
	tenantID tenancy.ID,
	fn func(ctx context.Context, tx pgx.Tx) error,
) error {
	if _, ok := TxFromContext(ctx); ok {
		return t.JoinTxPgxTenantCustomPlans(ctx, tenantID, fn)
	}
	return t.withinTenantTxOpts(ctx, tenantID, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, SetTenantAndCustomPlansOnTx, fn)
}

// JoinTxPgxPlatformSnapshot is [Transactor.JoinTxPgxPlatform] for a LIST PAGE read in several statements (a walk of keys, then the rows of
// the page): without a caller's transaction it opens a platform-scoped REPEATABLE READ, read-only one, so every statement of the page sees one
// snapshot (at READ COMMITTED a row changed between the walk and the read of its page was shown as it no longer matched). Like the tenant
// twin it cannot fail with a serialization error: a read-only transaction takes no write locks. Joining a caller's transaction runs on it
// as [Transactor.JoinTxPgxPlatform] does.
func (t *Transactor) JoinTxPgxPlatformSnapshot(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if _, ok := TxFromContext(ctx); ok {
		return t.JoinTxPgxPlatform(ctx, fn)
	}
	return t.withinTxPgxOpts(ctx, TxScopePlatform, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}
