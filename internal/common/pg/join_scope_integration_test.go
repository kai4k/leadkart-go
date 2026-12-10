//go:build integration

// arch-test:no-timeout-needed — every call carries t.Context().
// arch-test:raw-sql-justified — reads back the settings an entry point binds for its transaction
//   (plan_cache_mode, app.tenant_id); no typed helper reads a server setting.

package pg_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// JoinTxPgxTenant through the real unit-of-work entry points on a real pool: the scope and tenant
// each entry point records are what the join checks (the unit test builds the ctx by hand and so
// cannot see a missing recording). Review G2i S1.
func TestJoinTxPgxTenant_ThroughTheRealUnitOfWork(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), startPostgres(t))
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	tr := pg.NewTransactor(pool)
	tenantA, tenantB := uuid.NewString(), uuid.NewString()
	noop := func(context.Context, pgx.Tx) error { return nil }
	join := func(ctx context.Context, tenant string) error { return tr.JoinTxPgxTenant(ctx, tenant, noop) }

	tests := []struct {
		name string
		run  func(t *testing.T) error
		want error
	}{
		{"WithinTenantTx joins its own tenant", func(t *testing.T) error {
			return tr.WithinTenantTx(t.Context(), tenantA, func(ctx context.Context) error { return join(ctx, tenantA) })
		}, nil},
		{"WithinTenantTx refuses another tenant", func(t *testing.T) error {
			return tr.WithinTenantTx(t.Context(), tenantA, func(ctx context.Context) error { return join(ctx, tenantB) })
		}, pg.ErrJoinTenantMismatch},
		{"WithinTx(tenant) joins its own tenant", func(t *testing.T) error {
			ctx := tenancy.WithID(t.Context(), tenancy.ID(tenantA))
			return tr.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error { return join(ctx, tenantA) })
		}, nil},
		{"WithinTx(tenant) refuses another tenant", func(t *testing.T) error {
			ctx := tenancy.WithID(t.Context(), tenancy.ID(tenantA))
			return tr.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error { return join(ctx, tenantB) })
		}, pg.ErrJoinTenantMismatch},
		{"WithinTx(platform) is refused", func(t *testing.T) error {
			return tr.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error { return join(ctx, tenantA) })
		}, pg.ErrJoinUnscopedTx},
		{"platform then tenant: the inner tenant tx is joined", func(t *testing.T) error {
			return tr.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
				return tr.WithinTenantTx(ctx, tenantA, func(ctx context.Context) error { return join(ctx, tenantA) })
			})
		}, nil},
		{"tenant then platform: the inner platform tx is refused", func(t *testing.T) error {
			return tr.WithinTenantTx(t.Context(), tenantA, func(ctx context.Context) error {
				return tr.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error { return join(ctx, tenantA) })
			})
		}, pg.ErrJoinUnscopedTx},
	}
	for _, tc := range tests {
		// arch-test:serial — the subtests share one pool and one container.
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(t); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// JoinTxPgxTenantCustomPlans binds the tenant and plan_cache_mode = force_custom_plan for the
// transaction only, on its own transaction and on the caller's it joins; the next transaction on
// the same connection plans as the server does by default.
func TestJoinTxPgxTenantCustomPlans_BindsTheTenantAndCustomPlansForTheTransactionOnly(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(startPostgres(t))
	if err != nil {
		t.Fatalf("pool config: %v", err)
	}
	cfg.MaxConns = 1 // every transaction below runs on the same connection
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	tr := pg.NewTransactor(pool)
	tenant := uuid.NewString()
	settings := func(ctx context.Context, tx pgx.Tx) (mode, bound string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT current_setting('plan_cache_mode'), current_setting('app.tenant_id', true)`).Scan(&mode, &bound); err != nil {
			t.Fatalf("read settings: %v", err)
		}
		return mode, bound
	}
	expect := func(ctx context.Context, tx pgx.Tx, wantMode, wantTenant string) error {
		if mode, bound := settings(ctx, tx); mode != wantMode || bound != wantTenant {
			t.Errorf("plan_cache_mode %q, app.tenant_id %q; want %q, %q", mode, bound, wantMode, wantTenant)
		}
		return nil
	}

	if err := tr.JoinTxPgxTenantCustomPlans(t.Context(), tenant, func(ctx context.Context, tx pgx.Tx) error {
		return expect(ctx, tx, "force_custom_plan", tenant)
	}); err != nil {
		t.Fatalf("own transaction: %v", err)
	}
	if err := tr.WithinTenantTx(t.Context(), tenant, func(ctx context.Context) error {
		return tr.JoinTxPgxTenantCustomPlans(ctx, tenant, func(ctx context.Context, tx pgx.Tx) error {
			return expect(ctx, tx, "force_custom_plan", tenant)
		})
	}); err != nil {
		t.Fatalf("joined transaction: %v", err)
	}
	if err := tr.WithinTxPgxTenant(t.Context(), tenant, func(ctx context.Context, tx pgx.Tx) error {
		return expect(ctx, tx, "auto", tenant)
	}); err != nil {
		t.Fatalf("next transaction: %v", err)
	}
	if err := tr.WithinTenantTx(t.Context(), uuid.NewString(), func(ctx context.Context) error {
		return tr.JoinTxPgxTenantCustomPlans(ctx, tenant, func(context.Context, pgx.Tx) error { return nil })
	}); !errors.Is(err, pg.ErrJoinTenantMismatch) {
		t.Fatalf("join of another tenant's transaction: err = %v, want %v", err, pg.ErrJoinTenantMismatch)
	}
}

// WithinSavepoint rolls back only its own step: the caller's transaction keeps what it wrote before and
// after, the failed step's writes are gone, and a join inside the step still sees the caller's tenant.
func TestWithinSavepoint_RollsBackOnlyItsStep(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), startPostgres(t))
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	tr := pg.NewTransactor(pool)
	tenant := uuid.NewString()
	exec := func(ctx context.Context, sql string) error {
		return tr.JoinTxPgxTenant(ctx, tenant, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql)
			return err
		})
	}
	boom := errors.New("the step failed")
	var kept []int
	err = tr.WithinTenantTx(t.Context(), tenant, func(ctx context.Context) error {
		if err := exec(ctx, `CREATE TEMP TABLE savepoint_probe (n int) ON COMMIT DROP; INSERT INTO savepoint_probe VALUES (1)`); err != nil {
			return err
		}
		if err := tr.WithinSavepoint(ctx, func(ctx context.Context) error {
			if err := exec(ctx, `INSERT INTO savepoint_probe VALUES (2)`); err != nil {
				return err
			}
			return boom
		}); !errors.Is(err, boom) {
			t.Fatalf("failed step = %v, want its own error", err)
		}
		if err := tr.WithinSavepoint(ctx, func(ctx context.Context) error { return exec(ctx, `INSERT INTO savepoint_probe VALUES (3)`) }); err != nil {
			return err
		}
		tx, _ := pg.TxFromContext(ctx)
		rows, err := tx.Query(ctx, `SELECT n FROM savepoint_probe ORDER BY n`)
		if err != nil {
			return err
		}
		kept, err = pgx.CollectRows(rows, pgx.RowTo[int])
		return err
	})
	if err != nil {
		t.Fatalf("transaction: %v", err)
	}
	if len(kept) != 2 || kept[0] != 1 || kept[1] != 3 {
		t.Fatalf("rows kept = %v, want [1 3]", kept)
	}
}
