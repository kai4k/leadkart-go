//go:build integration

// arch-test:no-timeout-needed — every call carries t.Context().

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
	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
)

// JoinTxPgxTenant through the real unit-of-work entry points on a real pool: the scope and tenant
// each entry point records are what the join checks (the unit test builds the ctx by hand and so
// cannot see a missing recording). Review G2i S1.
func TestJoinTxPgxTenant_ThroughTheRealUnitOfWork(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), startPostgres(t))
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	tr := pg.NewTransactor(pool)
	tenantA, tenantB := uuid.NewString(), uuid.NewString()
	noop := func(context.Context, pgx.Tx) error { return nil }
	join := func(ctx context.Context, tenant string) error {
		return tr.JoinTxPgxTenant(ctx, tenancy.ID(tenant), noop)
	}

	tests := []struct {
		name string
		run  func(t *testing.T) error
		want error
	}{
		{"WithinTenantTx joins its own tenant", func(t *testing.T) error {
			return tr.WithinTenantTx(t.Context(), tenancy.ID(tenantA), func(ctx context.Context) error { return join(ctx, tenantA) })
		}, nil},
		{"WithinTenantTx refuses another tenant", func(t *testing.T) error {
			return tr.WithinTenantTx(t.Context(), tenancy.ID(tenantA), func(ctx context.Context) error { return join(ctx, tenantB) })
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
				return tr.WithinTenantTx(ctx, tenancy.ID(tenantA), func(ctx context.Context) error { return join(ctx, tenantA) })
			})
		}, nil},
		{"tenant then platform: the inner platform tx is refused", func(t *testing.T) error {
			return tr.WithinTenantTx(t.Context(), tenancy.ID(tenantA), func(ctx context.Context) error {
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
	t.Parallel()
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
		q := tsdb.New(tx)
		mode, err := q.ReadSetting(ctx, "plan_cache_mode")
		if err != nil {
			t.Fatalf("read plan_cache_mode: %v", err)
		}
		bound, err = q.ReadSetting(ctx, pg.GUCTenantID)
		if err != nil {
			t.Fatalf("read %s: %v", pg.GUCTenantID, err)
		}
		return mode, bound
	}
	expect := func(ctx context.Context, tx pgx.Tx, wantMode, wantTenant string) error {
		if mode, bound := settings(ctx, tx); mode != wantMode || bound != wantTenant {
			t.Errorf("plan_cache_mode %q, app.tenant_id %q; want %q, %q", mode, bound, wantMode, wantTenant)
		}
		return nil
	}

	if err := tr.JoinTxPgxTenantCustomPlans(t.Context(), tenancy.ID(tenant), func(ctx context.Context, tx pgx.Tx) error {
		return expect(ctx, tx, "force_custom_plan", tenant)
	}); err != nil {
		t.Fatalf("own transaction: %v", err)
	}
	if err := tr.WithinTenantTx(t.Context(), tenancy.ID(tenant), func(ctx context.Context) error {
		return tr.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenant), func(ctx context.Context, tx pgx.Tx) error {
			return expect(ctx, tx, "force_custom_plan", tenant)
		})
	}); err != nil {
		t.Fatalf("joined transaction: %v", err)
	}
	if err := tr.WithinTxPgxTenant(t.Context(), tenancy.ID(tenant), func(ctx context.Context, tx pgx.Tx) error {
		return expect(ctx, tx, "auto", tenant)
	}); err != nil {
		t.Fatalf("next transaction: %v", err)
	}
	if err := tr.WithinTenantTx(t.Context(), tenancy.ID(uuid.NewString()), func(ctx context.Context) error {
		return tr.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenant), func(context.Context, pgx.Tx) error { return nil })
	}); !errors.Is(err, pg.ErrJoinTenantMismatch) {
		t.Fatalf("join of another tenant's transaction: err = %v, want %v", err, pg.ErrJoinTenantMismatch)
	}
}
