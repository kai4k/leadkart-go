//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 100,000 receipts and 5,000 customer accounts in two statements as the schema owner (foreign keys
// off: the walks, not the order graph, are under test); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// AC3b fix wave 3 (N2): a company of 100,000 receipts of 5,000 customers (20 each), each with an account. A rep's scope is every lead
// assigned to them, most of them prospects:
//   - 2,000 leads of which 20 are customers: reduced to those 20 and read customer by customer, in milliseconds (the company's walk would
//     read about 100,000/20 x a page of the company's receipts, one heap fetch each, for every page);
//   - 300 customers (past the chunk of 200): two chunks of the customers' walk, merged;
//   - 2,000 customers (40%): ten chunks, merged (a scoped read is always per customer: TestReceiptList_AScopeIsAlwaysReadPerCustomer_WhateverTheCompanyHolds).
//
// Each is paged to its end in every sort and equals the scope's receipts sorted here.
func TestReceiptList_AScopeIsReducedToItsCustomersAndReadByTheStrategyItsShareChooses(t *testing.T) {
	ctx := t.Context()
	tid := uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.receipts", Where: "tenant_id = $1", Args: []any{tid}},
		pgtest.Rows{Table: "orders.customer_accounts", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
	        earmark, earmark_reason, created_at, created_by_membership_id)
	   SELECT gen_random_uuid(), $1, 9000 + g, md5('scope' || (g % 5000))::uuid, 100 + (g * 37) % 700, 'upi', current_date - (g % 400), 100 + (g * 37) % 700,
	          'none', '', now() - (g || ' seconds')::interval, gen_random_uuid()
	   FROM generate_series(0, 99999) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.customer_accounts (tenant_id, customer_lead_id, hold, hold_reason, version, created_by_membership_id,
	        updated_by_membership_id, updated_at)
	   SELECT $1, md5('scope' || k)::uuid, 'auto', '', 1, gen_random_uuid(), gen_random_uuid(), now() FROM generate_series(0, 4999) k`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipts`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.customer_accounts`)
	require.NoError(t, err)

	// a scope: the first `customers` customers and, to make `ids` leads, prospects who never paid
	scopeOf := func(customers, ids int) []string {
		rows, qerr := owner.Query(ctx, `SELECT (CASE WHEN k < $1 THEN md5('scope' || k) ELSE md5('prospect' || k) END)::uuid::text FROM generate_series(0, $2::int - 1) k`, customers, ids)
		require.NoError(t, qerr)
		out, cerr := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, cerr)
		return out
	}
	type receipt struct {
		id         string
		amount     int64
		receivedOn string
	}
	all := func(scope []string) []receipt {
		rows, qerr := owner.Query(ctx, `SELECT id::text, amount_paise, received_on::text FROM orders.receipts WHERE tenant_id = $1 AND customer_lead_id = ANY($2::uuid[])`, tid, scope)
		require.NoError(t, qerr)
		out, cerr := pgx.CollectRows(rows, func(r pgx.CollectableRow) (receipt, error) {
			var x receipt
			return x, r.Scan(&x.id, &x.amount, &x.receivedOn)
		})
		require.NoError(t, cerr)
		return out
	}

	pool := ordersPool(t)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	const page = 500 // a page of a scope of 40,000 receipts is 80 reads, not 2,000
	pageOf := func(scope []string, sort listquery.Sort, cursor pagination.Cursor) []query.ReceiptRow {
		rows, lerr := reader.ListReceiptsPage(ctx, tenant.ID(tid.String()), query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope}, sort, cursor, page)
		require.NoError(t, lerr)
		return rows
	}
	for _, tc := range []struct {
		name           string
		customers, ids int
	}{
		{"2,000 leads of which 20 are customers", 20, 2000},
		{"300 customers, 6% of the company's", 300, 2000},
		{"2,000 customers, 40% of the company's", 2000, 2000},
	} {
		scope := scopeOf(tc.customers, tc.ids)
		for _, sort := range []listquery.Sort{{Key: "date", Dir: listquery.Desc}, {Key: "date", Dir: listquery.Asc},
			{Key: "amount", Dir: listquery.Desc}, {Key: "amount", Dir: listquery.Asc}} {
			want := all(scope)
			slices.SortFunc(want, func(a, b receipt) int {
				c := strings.Compare(a.receivedOn, b.receivedOn)
				if sort.Key == "amount" {
					c = int(a.amount - b.amount)
				}
				if c == 0 {
					c = strings.Compare(a.id, b.id)
				}
				if sort.Dir == listquery.Desc {
					c = -c
				}
				return c
			})
			var got []string
			cursor := pagination.Cursor{}
			for {
				rows := pageOf(scope, sort, cursor)
				for _, r := range rows {
					got = append(got, r.ID)
				}
				if len(rows) < page {
					break
				}
				last := rows[len(rows)-1]
				cursor = pagination.Cursor{ID: last.ID, SortValue: last.ReceivedOn}
				if sort.Key == "amount" {
					amount := last.AmountPaise
					cursor = pagination.Cursor{ID: last.ID, Num: &amount}
				}
			}
			wantIDs := make([]string, len(want))
			for i, r := range want {
				wantIDs[i] = r.id
			}
			require.Equal(t, wantIDs, got, "%s, %s", tc.name, sort)
		}
	}

	// the reduction probes the receipts by customer, one probe per lead of the scope (the walks of both strategies are gated per shape in
	// TestReceiptReads_UseTheirIndexUnderCustomAndGenericPlans).
	common := func(ids []string) map[string]any { return map[string]any{"tenant_id": tid.String(), "lead_ids": ids} }
	pgtest.SortGate(t, pool, []pgtest.SortGateRow{
		{Name: "the scope's customers: 2,000 leads of which 20 paid", Statement: pgtest.ShippedStatement(t, "sql/receipts.sql", "ListReceiptCustomersOfScope"),
			Named: common(scopeOf(20, 2000)), Tenant: tid.String(), Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_orders_receipts_customer_amount"}, MinRows: 20},
	})

	// the sparse scope's first page costs the customers it has, not the company's receipts: best of five runs (a loaded machine
	// slows a run, never every one), measured at about 50 ms here (2,000 probes of the receipts' customer index, then 20 customers' walks), bounded by the scope; the bound is loose on purpose
	sparse := scopeOf(20, 2000)
	best := time.Hour
	for range 5 {
		start := time.Now()
		_, lerr := reader.ListReceiptsPage(ctx, tenant.ID(tid.String()), query.ReceiptFilter{RestrictToLeads: true, LeadIDs: sparse}, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 20)
		require.NoError(t, lerr)
		best = min(best, time.Since(start))
	}
	require.Less(t, best, 150*time.Millisecond, "a scope of 20 customers among 2,000 leads, in a company of 100,000 receipts")
}
