//go:build integration

// arch-test:no-timeout-needed — per-test clone database; bulk statements as the schema owner, on t.Context().
// arch-test:sql-contract — the export accept's capped counts on real Postgres under RLS.

package adapters_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/adapterstest"
)

// The count an export accept runs before it stores a request stops at the cap on an index: no scan of the
// table and no sort, for the company and for a member's customers.
func TestOrdersCounts_ReadTheListIndexesUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, q := replicaOwner(t)
	require.NoError(t, q.OrdersIZSeedOrderNumbersGate(ctx))
	require.NoError(t, adapterstest.SeedCustomerList(ctx, owner))
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "on", From: 5, To: 5004, Each: 1, Like: pgtest.Company("on", 0)}, "orders.orders")
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "ca", From: 5, To: 5004, Each: 1, Like: pgtest.Company("ca", 0)},
		"orders.receivables", "orders.customer_accounts", "orders.receipts")

	leads := make([]string, 40)
	for k := range leads {
		leads[k] = pgtest.Company("cal", 1+5*k)
	}
	rowCap := tablehttp.MaxExportRows + 1
	for _, c := range []struct {
		name, tenant string
		params       map[string]any
	}{
		{"CountOrdersCapped", pgtest.Company("on", 0), map[string]any{
			"state": "", "states": []string{}, "stock_short": false, "invoiced": false, "dispatched": false,
		}},
		{"CountReceivablesCapped", pgtest.Company("ca", 1), map[string]any{
			"missing_bill_number": false, "cheque_in_hand": false, "number_prefix": "",
		}},
		{"CountCustomerAccountsCapped", pgtest.Company("ca", 1), map[string]any{"overdue_before": "2027-01-01"}},
		{"CountReceiptsCapped", pgtest.Company("ca", 1), map[string]any{
			"statuses": []string{}, "methods": []string{}, "searching": false, "number_prefix": "", "reference_prefix": "",
			"search_lead_ids": []string{},
		}},
	} {
		st := pgtest.ShippedStatement(t, "sql/orders_export_counts.sql", c.name)
		for _, restricted := range []bool{false, true} {
			c.params["tenant_id"], c.params["row_cap"] = c.tenant, rowCap
			c.params["restrict_leads"], c.params["lead_ids"] = restricted, []string{}
			if restricted {
				c.params["lead_ids"] = leads
			}
			args := st.Args(t, nil, c.params)
			for mode, plan := range map[string]func(pgx.Tx) (string, error){
				"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
				"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
			} {
				dbtx, err := ordersPool(t).Begin(ctx)
				require.NoError(t, err)
				rlstest.SetSessionTenant(t, ctx, dbtx, tenancy.ID(c.tenant))
				got, err := plan(dbtx)
				require.NoError(t, dbtx.Rollback(context.WithoutCancel(ctx)))
				require.NoError(t, err)
				what := fmt.Sprintf("%s %s plan (restricted=%v):\n%s", c.name, mode, restricted, got)
				require.Contains(t, got, `"Node Type": "Limit"`, what)
				require.NotContains(t, got, `"Node Type": "Seq Scan"`, what)
				require.NotEmpty(t, pgtest.IndexNames(got), what)
				// the customers count unites its four sources, which a generic plan does by sorting
				if c.name != "CountCustomerAccountsCapped" {
					require.NotContains(t, got, `Sort"`, what)
				}
			}
		}
	}
}

// requireCountReadsIndex is for the lists whose own gate already seeds their corpus: the export's count reads an
// index under both plans.
func requireCountReadsIndex(t *testing.T, name, tenant string, params map[string]any) {
	t.Helper()
	ctx := t.Context()
	st := pgtest.ShippedStatement(t, "sql/orders_export_counts.sql", name)
	params["tenant_id"], params["row_cap"] = tenant, tablehttp.MaxExportRows+1
	args := st.Args(t, nil, params)
	dbtx, err := ordersPool(t).Begin(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, dbtx.Rollback(context.WithoutCancel(ctx))) }()
	rlstest.SetSessionTenant(t, ctx, dbtx, tenancy.ID(tenant))
	custom, err := st.Plan(ctx, dbtx, args...)
	require.NoError(t, err)
	generic, err := st.GenericPlan(ctx, dbtx, args...)
	require.NoError(t, err)
	for _, plan := range []string{custom, generic} {
		require.Contains(t, plan, `"Node Type": "Limit"`, "%s:\n%s", name, plan)
		require.NotContains(t, plan, `"Node Type": "Seq Scan"`, "%s:\n%s", name, plan)
		require.NotEmpty(t, pgtest.IndexNames(plan), "%s:\n%s", name, plan)
	}
}
