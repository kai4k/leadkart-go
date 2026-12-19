//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; bulk statements as the schema owner, on t.Context().
// arch-test:raw-sql-justified — seeds 116,000 cheques as the schema owner (FK triggers off: the plan, not the cheque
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

// Every offered sort of the cheque register walks its own index (ADR 0089): the whole company and one state (the reader
// plans custom: every filter is optional). One customer and a rep's scope read the customer index and sort what it returns,
// bounded by that customer's or that scope's cheques.
func TestChequeSorts_ReadTheirIndex(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.cheques", Where: "tenant_id IN (SELECT md5('cs' || g)::uuid FROM generate_series(0, 57) g)"})
	// 58 companies of 2,000 cheques, mostly cleared; a tenth of each company's for its large customer and the rest for
	// a hundred others
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name,
			amount_paise, cheque_date, received_on, state, presentations, created_by_membership_id, recorded_at, updated_at)
		 SELECT gen_random_uuid(), md5('cs' || (g % 58))::uuid,
		        CASE WHEN (g / 58) % 10 = 0 THEN md5('csbig' || (g % 58)) ELSE md5('csc' || (g % 5800)) END::uuid,
		        lpad(g::text, 6, '0'), 'HDFC Bank', 'hdfc bank', 'Drawer', 1 + (g * 7919) % 1000000,
		        date '2026-01-01' + (g / 580), date '2026-01-01',
		        (ARRAY['cleared','cleared','cleared','cleared','cleared','cleared','in_hand','deposited','bounced','returned'])[1 + (g / 58) % 10],
		        1, gen_random_uuid(), now(), now()
		 FROM generate_series(1, 116000) g`,
	} {
		_, err := owner.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	pgtest.Analyze(t, owner, "orders.cheques")
	var tidText, big string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('cs1')::uuid::text, md5('csbig1')::uuid::text`).Scan(&tidText, &big))
	rows, err := owner.Query(ctx, `SELECT md5('csc' || (1 + 58 * k))::uuid::text FROM generate_series(0, 4) k`)
	require.NoError(t, err)
	scope, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	tid := tenant.ID(tidText)

	middle := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	amount := int64(500000)
	var gate []pgtest.SortGateRow
	for _, c := range []struct {
		sort      listquery.Sort
		statement string
		state     string
		index     string // after idx_orders_cheques_
		keyset    string
	}{
		{chequeByDateAsc, "ListChequesPage", "", "tenant_date", "ROW(cheque_date, id) > ROW("},
		{chequeByDateDesc, "ListChequesByDateDesc", "", "tenant_date", "ROW(cheque_date, id) < ROW("},
		{chequeByAmount, "ListChequesByAmountDesc", "", "tenant_amount", "ROW(amount_paise, id) < ROW("},
		{chequeByDateDesc, "ListChequesPageNewest", "cleared", "tenant_state", "ROW(cheque_date, id) < ROW("},
		{chequeByDateAsc, "ListChequesPage", "cleared", "tenant_state", "ROW(cheque_date, id) > ROW("},
		{chequeByAmount, "ListChequesByAmountDesc", "cleared", "tenant_amount", "ROW(amount_paise, id) < ROW("},
	} {
		later := pagination.Cursor{SortValue: middle, ID: uuid.NewString()}
		if c.sort == chequeByAmount {
			later = pagination.Cursor{Num: &amount, ID: uuid.NewString()}
		}
		params, err := adapters.ChequePageParams(tid, query.ChequeFilter{State: c.state, Sort: c.sort}, later, 51)
		require.NoError(t, err)
		index := "idx_orders_cheques_" + c.index
		gate = append(gate, pgtest.SortGateRow{
			Name:      c.sort.String() + "/" + c.state,
			Statement: pgtest.ShippedStatement(t, "sql/cheques.sql", c.statement),
			Named:     namedParams(params), Tenant: tidText, Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{index}, WantIndexCond: map[string]string{index: c.keyset}, MinRows: 1,
		})
	}
	pgtest.SortGate(t, sharedPG.Pool(), gate)

	for _, c := range []struct {
		sort      listquery.Sort
		statement string
	}{{chequeByDateAsc, "ListChequesPage"}, {chequeByDateDesc, "ListChequesByDateDesc"}, {chequeByAmount, "ListChequesByAmountDesc"}} {
		for name, filter := range map[string]query.ChequeFilter{
			"customer": {CustomerLeadID: big},
			"scope":    {RestrictToLeads: true, LeadIDs: scope},
		} {
			t.Run(c.sort.String()+"/"+name, func(t *testing.T) { // arch-test:serial — shares one seeded tenant
				f := filter
				f.Sort = c.sort
				params, err := adapters.ChequePageParams(tid, f, pagination.Cursor{}, 51)
				require.NoError(t, err)
				requireIndexWalk(t, listPlan(t, tid, "sql/cheques.sql", c.statement, params), "idx_orders_cheques_customer", "customer_lead_id", true)
			})
		}
	}
}

var (
	chequeByDateAsc  = listquery.Sort{Key: query.ChequeSortDate, Dir: listquery.Asc}
	chequeByDateDesc = listquery.Sort{Key: query.ChequeSortDate, Dir: listquery.Desc}
	chequeByAmount   = listquery.Sort{Key: query.ChequeSortAmount, Dir: listquery.Desc}
)
