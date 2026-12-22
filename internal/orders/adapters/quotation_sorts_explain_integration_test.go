//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; bulk statements as the schema owner, on t.Context().
// arch-test:raw-sql-reason — seeds 116,000 quotations and their pending requests as the schema owner (FK triggers
// off: the plan, not the quotation graph, is under test) for realistic statistics.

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

var quotationStatementOf = map[string]string{
	"placed:desc": "ListQuotationsPage", "placed:asc": "ListQuotationsByPlacedAsc",
	"amount:desc": "ListQuotationsByAmountDesc", "amount:asc": "ListQuotationsByAmountAsc",
}

// Every offered sort of the quotation list walks its own index (ADR 0089): the whole company, one status and the
// needs-approval flag never sort (the flag hashes the company's pending requests, a work queue). One customer and a rep's
// scope read the customer index and sort what it returns, bounded by that customer's or that scope's rows (as
// TestListPages_WalkTheirIndexes).
func TestQuotationSorts_ReadTheirIndex(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	seeded := "tenant_id IN (SELECT md5('qs' || g)::uuid FROM generate_series(0, 57) g)"
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.quotations", Where: seeded}, pgtest.Rows{Table: "orders.approval_requests", Where: seeded})
	// 58 companies of 2,000 quotations in three states, a tenth of each company's for its large customer and the rest for
	// a hundred others; one draft in ten waits for a discount approval, beside as many decided requests
	const lead = `CASE WHEN (g / 58) % 10 = 0 THEN md5('qsbig' || (g % 58)) ELSE md5('qsc' || (g % 5800)) END::uuid`
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO orders.quotations (id, tenant_id, customer_lead_id, state, created_at, created_by_membership_id, number_seq, grand_total_paise)
		 SELECT md5('qsq' || g)::uuid, md5('qs' || (g % 58))::uuid, ` + lead + `, (ARRAY['draft','approved','rejected'])[g % 3 + 1],
		        timestamptz '2026-01-01 00:00:00Z' + (g || ' minutes')::interval, gen_random_uuid(), g, (g * 7919) % 1000000
		 FROM generate_series(1, 116000) g`,
		`INSERT INTO orders.approval_requests (id, tenant_id, kind, quotation_id, revision_number, requested_value, limit_at_request,
			created_by_membership_id, requester_rank, reason, state, created_at, subject_ref, customer_lead_id,
			decided_at, decided_by_membership_id, decision_reason)
		 SELECT gen_random_uuid(), md5('qs' || (g % 58))::uuid, 'discount', md5('qsq' || g)::uuid, 1, 800, 500, gen_random_uuid(), 50,
		        'matching the distributor rate', CASE WHEN g % 30 < 3 THEN 'pending' ELSE 'rejected' END, now(), 'QT-' || g, gen_random_uuid(),
		        CASE WHEN g % 30 < 3 THEN NULL ELSE now() END, CASE WHEN g % 30 < 3 THEN NULL ELSE gen_random_uuid() END,
		        CASE WHEN g % 30 < 3 THEN '' ELSE 'no' END
		 FROM generate_series(1, 116000, 3) g`,
	} {
		_, err := owner.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	pgtest.Analyze(t, owner, "orders.quotations", "orders.approval_requests")
	var tidText, big string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('qs1')::uuid::text, md5('qsbig1')::uuid::text`).Scan(&tidText, &big))
	rows, err := owner.Query(ctx, `SELECT md5('qsc' || (1 + 58 * k))::uuid::text FROM generate_series(0, 4) k`)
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
			filter query.QuotationListFilter
			index  string // after idx_orders_quotations_tenant_
			sorts  bool
		}{
			{"none", query.QuotationListFilter{}, index, false},
			{"status", query.QuotationListFilter{Statuses: []string{"draft"}}, statusIndex, false},
			{"needs approval", query.QuotationListFilter{NeedsApproval: true}, index, false},
			{"customer", query.QuotationListFilter{CustomerLeadID: big}, "lead_created", true},
			{"scope", query.QuotationListFilter{RestrictToLeads: true, LeadIDs: scope}, "lead_created", true},
		} {
			f := c.filter
			f.Sort = sort
			params, err := adapters.QuotationPageParams(tid, f, later, 51)
			require.NoError(t, err)
			name, walked := sort.String()+"/"+c.name, "idx_orders_quotations_tenant_"+c.index
			if c.sorts {
				t.Run(name, func(t *testing.T) { // arch-test:serial — shares one seeded tenant
					plan := listPlan(t, tid, "sql/quotations.sql", quotationStatementOf[sort.String()], params)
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
			row := pgtest.SortGateRow{
				Name:      name,
				Statement: pgtest.ShippedStatement(t, "sql/quotations.sql", quotationStatementOf[sort.String()]),
				Named:     namedParams(params), Tenant: tidText, Modes: []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: []string{walked}, WantIndexCond: map[string]string{walked: keyset}, MinRows: 1,
			}
			if c.name == "needs approval" {
				// the flag's semi-join probes one quotation's pending request: the ordered decide-box index or the
				// pending-quotation key, whichever the planner prices lower
				row.WantIndexes = append(row.WantIndexes, "idx_orders_approval_requests_tenant_pending")
				row.AltIndexes = map[string][]string{
					"idx_orders_approval_requests_tenant_pending": {"uq_orders_approval_requests_pending_quotation"},
				}
			}
			gate = append(gate, row)
		}
	}
	pgtest.SortGate(t, sharedPG.Pool(), gate)
}
