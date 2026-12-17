//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; one bounded seed statement and short reads.
// arch-test:sql-contract — the Home's cheque counters and first rows on real Postgres under RLS.
// arch-test:raw-sql-justified — seeds 100,000 cheques and 4,000 returns as the schema owner (FK triggers off: the plan, not the
// register graph, is under test) and plans the SHIPPED statements.

package adapters_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
)

// seedChequeCompanies makes 5 companies of 20,000 cheques each (mostly cleared or handed back, as in
// life: the cheques in play are a small part of the register) and returns company 1's id. Each company's
// cheques are spread over its own 4,000 customers, 5 each in 5 states, as a company of many customers is: no
// list of most common (company, customer) pairs could hold the pairs, so the planner prices a scope as it
// would in production (lane ST fix round 1b).
func seedChequeCompanies(t *testing.T) (*pgx.Conn, uuid.UUID) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	seeded := "tenant_id IN (SELECT md5('hc' || g)::uuid FROM generate_series(0, 4) g)"
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one cheque
	tail := pgtest.Tail{Seed: "hc", From: 5, To: 5004, Each: 1, Like: pgtest.Company("hc", 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.cheque_returns", Where: seeded}, pgtest.Rows{Table: "orders.cheques", Where: seeded},
		tail.Rows("orders.cheque_returns"), tail.Rows("orders.cheques"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// states by g % 25: 20 cleared, 2 in hand, 1 deposited, 1 bounced, 1 returned
	_, err = owner.Exec(ctx, `INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name,
			amount_paise, cheque_date, received_on, state, presentations, created_by_membership_id, recorded_at, updated_at)
		SELECT md5('hcc' || g)::uuid, md5('hc' || (g % 5))::uuid, md5('hl' || (g % 5) || '-' || ((g / 5) / 5))::uuid, lpad((g % 999999)::text, 6, '0'), 'HDFC Bank', 'hdfc bank', 'Drawer',
		       100000 + g, current_date + ((g % 40) - 20),
		       current_date - 30,
		       (ARRAY['cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared',
		              'cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared',
		              'in_hand','in_hand','deposited','bounced','returned'])[1 + (g / 5) % 25],
		       1, gen_random_uuid(), now(), now()
		FROM generate_series(1, 100000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.cheque_returns (id, tenant_id, cheque_id, presentation, reason, s138_eligible, memo_received_on, created_by_membership_id, recorded_at)
		SELECT gen_random_uuid(), tenant_id, id, 1, 'insufficient_funds', true, current_date - 10, gen_random_uuid(), now()
		FROM orders.cheques WHERE state = 'bounced' AND tenant_id IN (SELECT md5('hc' || g)::uuid FROM generate_series(0, 4) g)`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "orders.cheques", "orders.cheque_returns") // and analysed
	var tid uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('hc1')::uuid`).Scan(&tid))
	return owner, tid
}

// The Home reads the register through the shape that fits each question: the counters in one pass over the
// cheques in play, the first cheque to deposit by the in-hand date index with no sort, the notices through
// the bounced cheque and its return. A sequential scan fails; a rep's scope is planned too.
func TestHomeCheques_Statements_UseTheirIndexes(t *testing.T) {
	owner, tid := seedChequeCompanies(t)
	ctx := t.Context()
	today := time.Now().UTC().Truncate(24 * time.Hour)
	// a rep's scope: 40 of the company's own leads, each with its history of cheques (200 in every state),
	// never leads the register does not hold, which any index answers by reading nothing
	var leads []string
	require.NoError(t, owner.QueryRow(ctx, `SELECT array_agg(md5('hl1-' || k)::uuid::text ORDER BY k) FROM generate_series(0, 39) k`).Scan(&leads))
	require.Len(t, leads, 40)
	named := func(restricted bool) map[string]any {
		ls := []string{}
		if restricted {
			ls = leads
		}
		return map[string]any{
			"tenant_id": tid.String(), "today": today, "week_end": today.AddDate(0, 0, 7), "fresh_from": cheque.FreshFrom(today),
			"restrict_leads": restricted, "lead_ids": ls,
		}
	}
	// Every read, a rep's scope too, is bounded by the company's cheques in play (its live work), never by the
	// scope's whole cheque history in every state (idx_orders_cheques_customer). Each cheque index read carries
	// its bound in the index condition (bounds: a read of an index with none fails), and the custom plan of a
	// scope also fixes the scope's leads there (migration 20261214400006: the lead ends the state index's key).
	// The index set is exact: the scope's custom plan of the first cheque to deposit reads the state index (the
	// in-hand state, the date and the leads in its condition), every other plan its own; a notice's return is
	// read by its key.
	type gate struct {
		indexes []string
		scope   []string // the indexes of a scope's custom plan, when they differ
		noSort  bool
	}
	bounds := map[string]string{
		"idx_orders_cheques_tenant_state": "(state = ", "idx_orders_cheques_in_hand_date": "(cheque_date >= ",
		"cheque_returns_tenant_id_cheque_id_presentation_key": "(cheque_id = c.id)",
	}
	const scopeBound = "customer_lead_id = ANY "
	returnKeys := pgtest.UniqueKeysWith(t, ordersPool(t), "orders.cheque_returns", "cheque_id")
	for name, g := range map[string]gate{
		"HomeChequeTotals":         {indexes: []string{"idx_orders_cheques_tenant_state"}},
		"HomeFirstChequeToDeposit": {indexes: []string{"idx_orders_cheques_in_hand_date"}, scope: []string{"idx_orders_cheques_tenant_state"}, noSort: true},
		"HomeChequeNoticesDue":     {indexes: []string{"cheque_returns_tenant_id_cheque_id_presentation_key", "idx_orders_cheques_tenant_state"}},
		"HomeLatestOpenBounce":     {indexes: []string{"idx_orders_cheques_tenant_state"}, noSort: true},
	} {
		st := pgtest.ShippedStatement(t, "sql/home_facts.sql", name)
		for _, restricted := range []bool{false, true} {
			args := st.Args(t, nil, named(restricted))
			for mode, plan := range map[string]func(pgx.Tx) (string, error){
				"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
				"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
			} {
				dbtx, err := ordersPool(t).Begin(ctx)
				require.NoError(t, err)
				rlstest.SetSessionTenant(t, ctx, dbtx, tid.String())
				got, err := plan(dbtx)
				require.NoError(t, dbtx.Rollback(ctx))
				require.NoError(t, err)
				what := fmt.Sprintf("%s (%s, restricted=%v)", name, mode, restricted)
				scoped := restricted && mode == "custom"
				want := g.indexes
				if scoped && g.scope != nil {
					want = g.scope
				}
				require.Equal(t, want, pgtest.IndexNames(got), "%s reads other indexes:\n%s", what, got)
				pgtest.ParsePlan(t, got).Walk(func(n pgtest.PlanNode) {
					if n.IndexName == "" {
						return
					}
					bound, ok := bounds[n.IndexName]
					require.True(t, ok, "%s reads %s, which has no bound:\n%s", what, n.IndexName, got)
					require.Contains(t, n.IndexCond, bound, "%s reads %s past its bound:\n%s", what, n.IndexName, got)
					if scoped && n.Relation == "cheques" {
						require.Contains(t, n.IndexCond, scopeBound, "%s reads %s past the scope:\n%s", what, n.IndexName, got)
					}
				})
				if name == "HomeChequeNoticesDue" {
					returnKeys.RequireProbes(t, got, name+" "+mode)
				}
				require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s scans the table:\n%s", what, got)
				if g.noSort {
					require.NotContains(t, got, `"Node Type": "Sort"`, "%s sorts instead of walking its index:\n%s", what, got)
				}
			}
		}
	}
}

// The adapter's answer is what the statements say: the counters, the first cheque to deposit and the
// bounced cheque whose notice is due, inside a company's own rows.
func TestHomeCheques_ReadsTheRegister(t *testing.T) {
	owner, tid := seedChequeCompanies(t)
	ctx := t.Context()
	pool := ordersPool(t)
	facts := adapters.NewHomeFacts(pool, pg.NewTransactor(pool))
	today := time.Now().UTC().Truncate(24 * time.Hour)
	// a stale cheque still in hand (dated 200 days ago) is not "to deposit": it can only be handed back (RCV-I7)
	_, err := owner.Exec(ctx, `INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name,
			amount_paise, cheque_date, received_on, state, presentations, created_by_membership_id, recorded_at, updated_at)
		VALUES (gen_random_uuid(), $1, gen_random_uuid(), '999999', 'Stale Bank', 'stale bank', 'Drawer', 777, current_date - 200, current_date - 200,
		        'in_hand', 1, gen_random_uuid(), now(), now())`, tid.String())
	require.NoError(t, err)
	// a bounce whose 30 notice days ran out 10 days ago is lapsed, not "notice due" for ever; a settled
	// bounce is not open (RCV-I8)
	_, err = owner.Exec(ctx, `WITH c AS (
			INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name,
				amount_paise, cheque_date, received_on, state, presentations, created_by_membership_id, recorded_at, updated_at)
			VALUES (gen_random_uuid(), $1, gen_random_uuid(), '999998', 'Lapsed Bank', 'lapsed bank', 'Drawer', 888, current_date - 45, current_date - 45,
			        'bounced', 1, gen_random_uuid(), now(), now()),
			       (gen_random_uuid(), $1, gen_random_uuid(), '999997', 'Settled Bank', 'settled bank', 'Drawer', 999, current_date - 12, current_date - 12,
			        'settled', 1, gen_random_uuid(), now(), now())
			RETURNING id, tenant_id, cheque_date)
		INSERT INTO orders.cheque_returns (id, tenant_id, cheque_id, presentation, reason, s138_eligible, memo_received_on, settled_on, created_by_membership_id, recorded_at)
		SELECT gen_random_uuid(), tenant_id, id, 1, 'insufficient_funds', true, cheque_date + 5,
		       CASE WHEN cheque_date = current_date - 12 THEN current_date ELSE NULL END, gen_random_uuid(), now() FROM c`, tid.String())
	require.NoError(t, err)

	got, err := facts.Cheques(tenancy.WithID(ctx, tenancy.ID(tid.String())), tenancy.ID(tid.String()), homefacts.LeadRestriction{}, today)
	require.NoError(t, err)

	var inHandDue, deposited, bounced int64
	require.NoError(t, owner.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state = 'in_hand' AND cheque_date <= current_date AND cheque_date >= $2),
			count(*) FILTER (WHERE state = 'deposited'), count(*) FILTER (WHERE state = 'bounced')
		FROM orders.cheques WHERE tenant_id = $1`, tid.String(), cheque.FreshFrom(today)).Scan(&inHandDue, &deposited, &bounced))
	require.Positive(t, inHandDue)
	require.Equal(t, inHandDue, got.ToDeposit.Count, "the stale cheque is not counted")
	require.NotEqual(t, "999999", got.FirstToDeposit.Number, "the stale cheque is never the first to deposit")
	require.Equal(t, deposited, got.InClearing.Count)
	require.Equal(t, bounced, got.BouncedOpen.Count, "the settled bounce is not open")
	require.Equal(t, bounced-1, got.NoticesDue, "every bounced cheque here is a Section 138 return with no notice yet, but the lapsed one")
	require.NotNil(t, got.FirstToDeposit)
	require.NotNil(t, got.FirstNoticeDue)
	// the owner's "cheques bounced" row is the open bounce with the latest date (RCV-M11)
	var latest string
	require.NoError(t, owner.QueryRow(ctx, `SELECT cheque_number FROM orders.cheques WHERE tenant_id = $1 AND state = 'bounced'
		ORDER BY cheque_date DESC, id DESC LIMIT 1`, tid.String()).Scan(&latest))
	require.NotNil(t, got.LatestBounced)
	require.Equal(t, latest, got.LatestBounced.Number)
	require.Equal(t, got.FirstNoticeDue.NoticeDueBy, time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -10+30), "the memo date plus 30 days")
	require.True(t, got.FirstToDeposit.StaleOn.Equal(got.FirstToDeposit.ChequeDate.AddDate(0, 3, 0)))
}

// Final review contract Minor 3: a deposit slip reads its cheques by id in one statement (ListChequesByIDs), one probe
// of the primary key (tenant_id, id) per asked id under the custom and the generic plan, as GetReceiptsByIDs does: no
// Seq Scan, no other index, the key always fixing tenant_id.
func TestChequesByIDs_ProbeThePrimaryKey(t *testing.T) {
	_, tid := seedChequeCompanies(t)
	st := pgtest.ShippedStatement(t, "sql/cheques.sql", "ListChequesByIDs")
	ids := []string{uuid.NewString(), uuid.NewString()}
	for mode, plan := range st.PlanBoth(t, ordersPool(t), tid.String(), st.Args(t, nil, map[string]any{"tenant_id": tid.String(), "ids": ids})...) {
		what := "ListChequesByIDs " + mode
		require.Equal(t, []string{"cheques_pkey"}, pgtest.IndexNames(plan), "%s reads another index:\n%s", what, plan)
		pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
			require.NotEqual(t, "Seq Scan", n.NodeType, "%s: Seq Scan of %s:\n%s", what, n.Relation, plan)
			if n.IndexName != "" {
				require.Regexp(t, `\btenant_id = `, n.IndexCond, "%s walks the key without fixing tenant_id:\n%s", what, plan)
			}
		})
	}
}
