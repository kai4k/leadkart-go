//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): the insert and the read of inventory.stock_requests,
// the decision ledger of the saga requests, against real Postgres under RLS.
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:parallel-safe — every test mints a FRESH tenant and the table is RLS-scoped, so tests
// are isolated by tenant.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
)

func newStockRequests(t *testing.T) *adapters.StockRequestRepository {
	t.Helper()
	p := repoFixture(t)
	return adapters.NewStockRequestRepository(p, pg.NewTransactor(p))
}

func TestStockRequestRepository_AddThenGetReturnsTheDecision(t *testing.T) {
	t.Parallel()
	repo := newStockRequests(t)
	tid := seedTenant(t, repoFixture(t))
	actor := membership.ID(ids.NewV7().String())
	id := stockrequest.ID(ids.NewV7().String())
	at := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	want, err := stockrequest.NewRefused(id, tid, stockrequest.KindOrderShipment, "order-1", stockrequest.ReasonOrderStockMismatch,
		[]byte(`{"reason":"order_stock_mismatch"}`), actor, at)
	require.NoError(t, err)

	require.NoError(t, repo.Add(t.Context(), want))
	got, err := repo.GetByID(t.Context(), tid, id)

	require.NoError(t, err)
	require.Equal(t, id, got.ID())
	require.Equal(t, stockrequest.KindOrderShipment, got.Kind())
	require.Equal(t, "order-1", got.SourceID())
	require.Equal(t, stockrequest.OutcomeRefused, got.Outcome())
	require.Equal(t, stockrequest.ReasonOrderStockMismatch, got.Reason())
	require.JSONEq(t, `{"reason":"order_stock_mismatch"}`, string(got.Answer()))
	require.Equal(t, actor, got.Actor())
	require.True(t, at.Equal(got.DecidedAt()))
}

func TestStockRequestRepository_AddTwiceConflicts(t *testing.T) {
	t.Parallel()
	repo := newStockRequests(t)
	tid := seedTenant(t, repoFixture(t))
	actor := membership.ID(ids.NewV7().String())
	id := stockrequest.ID(ids.NewV7().String())
	mk := func() *stockrequest.Request {
		r, err := stockrequest.NewDone(id, tid, stockrequest.KindMakerReturn, "note-1", []byte(`{}`), actor, time.Now().UTC())
		require.NoError(t, err)
		return r
	}

	require.NoError(t, repo.Add(t.Context(), mk()))
	require.ErrorIs(t, repo.Add(t.Context(), mk()), stockrequest.ErrAlreadyDecided,
		"concurrent duplicates retry and then find the row")
}

func TestStockRequestRepository_AnUnknownRequestIsNotFound(t *testing.T) {
	t.Parallel()
	repo := newStockRequests(t)
	_, err := repo.GetByID(t.Context(), seedTenant(t, repoFixture(t)), stockrequest.ID(ids.NewV7().String()))
	require.ErrorIs(t, err, stockrequest.ErrNotFound)
}

func TestStockRequestRepository_RLS(t *testing.T) {
	t.Parallel()
	repo := newStockRequests(t)
	a, b := seedTenant(t, repoFixture(t)), seedTenant(t, repoFixture(t))
	id := stockrequest.ID(ids.NewV7().String())
	r, err := stockrequest.NewDone(id, a, stockrequest.KindPurchaseReceipt, "receipt-1", []byte(`{}`), membership.ID(ids.NewV7().String()), time.Now().UTC())
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), r))

	_, err = repo.GetByID(t.Context(), b, id)
	require.ErrorIs(t, err, stockrequest.ErrNotFound, "another company never sees the decision")
	_, err = repo.GetByID(t.Context(), a, id)
	require.NoError(t, err)

	// a row of company A written under company B's scope is refused by the policy
	mine, err := stockrequest.NewDone(stockrequest.ID(ids.NewV7().String()), a, stockrequest.KindPurchaseReceipt, "receipt-2", []byte(`{}`),
		membership.ID(ids.NewV7().String()), time.Now().UTC())
	require.NoError(t, err)
	tx := pg.NewTransactor(repoFixture(t))
	require.Error(t, tx.WithinTenantTx(t.Context(), b.String(), func(ctx context.Context) error { return repo.Add(ctx, mine) }))
}
