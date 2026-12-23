//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// RW2-2: the numbers of a page of orders in one read, this company's only.
func TestOrderNumbers_NamesThePageOfOrdersOfTheCompany(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderRepository(pool, tx)
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	at := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	a, b := seedOrderAt(t, repo, tid, uuid.NewString(), at), seedOrderAt(t, repo, tid, uuid.NewString(), at.Add(time.Minute))
	foreign := seedOrderAt(t, repo, other, uuid.NewString(), at)
	got, err := adapters.NewOrderNumbers(pool, tx).NumberDisplays(t.Context(), tenancy.ID(tid), []string{a.ID().String(), b.ID().String(), foreign.ID().String(), uuid.NewString()})
	require.NoError(t, err)
	require.Len(t, got, 2, "another company's order and an unknown id are absent")
	require.Equal(t, documentnumber.Format(documentnumber.KindSalesOrder, a.NumberSeq()), got[a.ID().String()])
	require.Equal(t, documentnumber.Format(documentnumber.KindSalesOrder, b.NumberSeq()), got[b.ID().String()])
}

// The batched read is primary-key lookups under a custom and a generic plan, with realistic statistics
// (a company of 30,000 orders beside 10,000 of other companies), never a scan of a company's orders.
func TestOrderNumbers_UseThePrimaryKeyUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, q := replicaOwner(t)
	// the seeded pages go back too: the Home's plan gates share the table. Beside the five companies, a
	// long tail of 5,000 one-order companies (md5('on' || 5..5004), lane CR): there a generic plan of
	// `tenant_id = $1 AND id = ANY($2)` walked the company's orders through idx_orders_orders_tenant_created.
	tail := pgtest.Tail{Seed: "on", From: 5, To: 5004, Each: 1, Like: pgtest.Company("on", 0)}
	require.NoError(t, q.OrdersIZSeedOrderNumbersGate(ctx))
	pgtest.SeedTail(t, owner, tail, "orders.orders")
	pgtest.Analyze(t, owner, "orders.orders")
	tid := uuid.MustParse(pgtest.Company("on", 0))
	page, err := q.OrdersIZNewestOrderIDs(ctx, tid.String())
	require.NoError(t, err)

	// every read of an order is a probe of its key, (tenant_id, id) both fixed: orders_pkey walked by the
	// company alone is the whole company, the walk the statement exists to avoid
	keys := pgtest.UniqueKeysWith(t, ordersPool(t), "orders.orders", "id")
	st := pgtest.ShippedStatement(t, "sql/orders.sql", "ListOrderNumbersByIDs")
	args := st.Args(t, nil, map[string]any{"tenant_id": tid.String(), "order_ids": page})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
		"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
	} {
		dbtx, err := ordersPool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, dbtx, tenancy.ID(tid.String()))
		got, err := plan(dbtx)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		assert.Equal(t, []string{"orders_pkey"}, pgtest.IndexNames(got), "%s plan reads another index than the primary key", mode)
		keys.RequireProbes(t, got, mode+" ListOrderNumbersByIDs")
		assert.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s plan scans the table", mode)
	}
}
