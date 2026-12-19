//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; bulk statements as the schema owner, on t.Context().
// arch-test:raw-sql-justified — seeds 116,000 orders as the schema owner (FK triggers off: the plan, not the order
// graph, is under test) for realistic statistics.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

var orderStatementOf = map[string]string{
	"placed:desc": "ListOrdersPage", "placed:asc": "ListOrdersByPlacedAsc",
	"amount:desc": "ListOrdersByAmountDesc", "amount:asc": "ListOrdersByAmountAsc",
}

// Every offered sort of the order list walks its own index (ADR 0089): the whole company, one status and the
// dispatched flag never sort. One customer and a rep's scope read the customer index and sort what it returns, bounded
// by that customer's or that scope's rows (as TestListPages_WalkTheirIndexes).
func TestOrderSorts_ReadTheirIndex(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.orders", Where: "tenant_id IN (SELECT md5('os' || g)::uuid FROM generate_series(0, 57) g)"})
	// 58 companies of 2,000 orders in three states, a tenth of each company's for its large customer and the rest for a
	// hundred others; half are dispatched
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, created_at, created_by_membership_id,
			number_seq, seller_membership_id, company_state_code, place_of_supply, round_off_rule, grand_total_paise, subtotal_paise, dispatched_at)
		 SELECT gen_random_uuid(), md5('os' || (g % 58))::uuid, gen_random_uuid(),
		        CASE WHEN (g / 58) % 10 = 0 THEN md5('osbig' || (g % 58)) ELSE md5('osc' || (g % 5800)) END::uuid,
		        (ARRAY['confirmed','packed','delivered'])[g % 3 + 1], timestamptz '2026-01-01 00:00:00Z' + (g || ' minutes')::interval,
		        gen_random_uuid(), g, gen_random_uuid(), '29', '29', false, (g * 7919) % 1000000, (g * 7919) % 1000000, CASE WHEN (g / 58) % 2 = 0 THEN now() END
		 FROM generate_series(1, 116000) g`,
	} {
		_, err := owner.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	pgtest.Analyze(t, owner, "orders.orders")
	var tidText, big string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('os1')::uuid::text, md5('osbig1')::uuid::text`).Scan(&tidText, &big))
	rows, err := owner.Query(ctx, `SELECT md5('osc' || (1 + 58 * k))::uuid::text FROM generate_series(0, 4) k`)
	require.NoError(t, err)
	scope, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	tid := tenant.ID(tidText)

	placedAfter := time.Date(2026, 2, 15, 0, 0, 0, 0, time.UTC)
	amountAfter := int64(500000)
	var gate []pgtest.SortGateRow
	for _, sort := range []listquery.Sort{
		{Key: "placed", Dir: listquery.Desc}, {Key: "placed", Dir: listquery.Asc},
		{Key: "amount", Dir: listquery.Desc}, {Key: "amount", Dir: listquery.Asc},
	} {
		column, cmp, index := "created_at", "<", "created"
		later := pagination.Cursor{SortValue: placedAfter, ID: uuid.NewString()}
		if sort.Key == "amount" {
			column, index, later = "grand_total_paise", "amount", pagination.Cursor{Num: &amountAfter, ID: uuid.NewString()}
		}
		if sort.Dir == listquery.Asc {
			cmp = ">"
		}
		keyset := "ROW(" + column + ", id) " + cmp + " ROW("
		// one status walks the state index for the date sorts; no index leads (state, amount): the amount walk filters it
		statusIndex := "state_created"
		if sort.Key == "amount" {
			statusIndex = index
		}
		for _, c := range []struct {
			name   string
			filter query.OrderListFilter
			index  string // after idx_orders_orders_tenant_
			sorts  bool
		}{
			{"none", query.OrderListFilter{}, index, false},
			{"status", query.OrderListFilter{Statuses: []string{"confirmed"}}, statusIndex, false},
			{"dispatched", query.OrderListFilter{Dispatched: true}, index, false},
			{"customer", query.OrderListFilter{CustomerLeadID: big}, "lead_created", true},
			{"scope", query.OrderListFilter{RestrictToLeads: true, LeadIDs: scope}, "lead_created", true},
		} {
			f := c.filter
			f.Sort = sort
			params, err := adapters.ListPageParams(tid, f, later, 51)
			require.NoError(t, err)
			name, walked := sort.String()+"/"+c.name, "idx_orders_orders_tenant_"+c.index
			if c.sorts {
				t.Run(name, func(t *testing.T) { // arch-test:serial — shares one seeded tenant
					plan := listPlan(t, tid, "sql/orders.sql", orderStatementOf[sort.String()], params)
					// no index leads (customer, amount): the date sorts keep their keyset in the Index Cond, the
					// amount sorts seek the customers there and sort them
					cond := keyset
					if sort.Key == "amount" {
						cond = "customer_lead_id"
					}
					requireIndexWalk(t, plan, walked, cond, true)
				})
				continue
			}
			gate = append(gate, pgtest.SortGateRow{
				Name:      name,
				Statement: pgtest.ShippedStatement(t, "sql/orders.sql", orderStatementOf[sort.String()]),
				Named:     namedParams(params), Tenant: tidText, Modes: []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: []string{walked}, WantIndexCond: map[string]string{walked: keyset}, MinRows: 1,
			})
		}
	}
	pgtest.SortGate(t, sharedPG.Pool(), gate)
}
