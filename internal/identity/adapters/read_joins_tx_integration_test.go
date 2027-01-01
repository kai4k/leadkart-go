//go:build integration

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy"
)

// TestRoleHierarchyEdgeRepository_GetActiveByChild_ReadsThroughTheSurroundingTx
// pins that the edge read SetRoleParentHandler makes under the tenant authority
// lock uses that transaction. On a pool of ONE connection a read that asked for a
// connection of its own could never be served (the transaction holds the only
// one): the shape that, at N concurrent calls on a pool of N, stalls every
// request of every tenant.
func TestRoleHierarchyEdgeRepository_GetActiveByChild_ReadsThroughTheSurroundingTx(t *testing.T) {
	t.Parallel()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)

	tx := pg.NewTransactor(pool)
	edges := adapters.NewRoleHierarchyEdgeRepository(pool, tx)
	tid := tenancy.ID(ids.NewV7().String())
	ctx, cancel := context.WithTimeout(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), 5*time.Second)
	defer cancel()

	err = tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		_, gerr := edges.GetActiveByChild(ctx, tid, role.ID(ids.NewV7().String()))
		return gerr
	})
	if !errors.Is(err, rolehierarchy.ErrEdgeNotFound) {
		t.Fatalf("GetActiveByChild inside a tx on a one-connection pool = %v, want ErrEdgeNotFound at once (it must read through the tx, not wait for a second connection)", err)
	}
}

// TestPersonRepository_GetByEmail_ReadsThroughTheSurroundingTx (re-review 2 OOS-B): a guarded
// email change asks whether the address is taken while it holds the tenant authority lock and the
// person row; that read uses the guard's transaction, never a second pooled connection.
func TestPersonRepository_GetByEmail_ReadsThroughTheSurroundingTx(t *testing.T) {
	t.Parallel()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)

	tx := pg.NewTransactor(pool)
	persons := adapters.NewPersonRepository(pool, tx)
	addr, err := email.New("nobody-" + ids.NewV7().String() + "@example.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	ctx, cancel := context.WithTimeout(tenancy.WithID(t.Context(), tenancy.ID(ids.NewV7().String())), 5*time.Second)
	defer cancel()

	err = tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		_, gerr := persons.GetByEmail(ctx, addr)
		return gerr
	})
	if !errors.Is(err, person.ErrNotFound) {
		t.Fatalf("GetByEmail inside a tx on a one-connection pool = %v, want ErrNotFound at once (it must read through the tx, not wait for a second connection)", err)
	}
}

// TestPermissionRequestRepository_GetPendingForMembership_ReadsThroughTheSurroundingTx: a departure
// reads the waiting requests while it holds the tenant authority lock (PBI-100).
func TestPermissionRequestRepository_GetPendingForMembership_ReadsThroughTheSurroundingTx(t *testing.T) {
	t.Parallel()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)

	tx := pg.NewTransactor(pool)
	requests := adapters.NewPermissionRequestRepository(pool, tx)
	tid := tenancy.ID(ids.NewV7().String())
	ctx, cancel := context.WithTimeout(tenancy.WithID(t.Context(), tid), 5*time.Second)
	defer cancel()

	err = tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		_, gerr := requests.GetPendingForMembership(ctx, tid, memberid.ID(ids.NewV7().String()))
		return gerr
	})
	if err != nil {
		t.Fatalf("GetPendingForMembership inside a tx on a one-connection pool = %v, want nil at once", err)
	}
}
