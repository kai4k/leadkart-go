//go:build integration

// arch-test:no-timeout-needed — per-test clone database; one bounded seed statement and short reads.
// arch-test:sql-contract — the Home's cheque counters and first rows on real Postgres under RLS.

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
	"github.com/leadkart/leadkart-go/internal/orders/adapters/adapterstest"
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
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one cheque
	tail := pgtest.Tail{Seed: "hc", From: 5, To: 5004, Each: 1, Like: pgtest.Company("hc", 0)}
	require.NoError(t, adapterstest.ReplicaRole(ctx, owner))
	// states by g % 25: 20 cleared, 2 in hand, 1 deposited, 1 bounced, 1 returned
	require.NoError(t, adapterstest.SeedHomeCheques(ctx, owner))
	pgtest.SeedTail(t, owner, tail, "orders.cheques", "orders.cheque_returns") // and analysed
	return owner, uuid.MustParse(pgtest.Company("hc", 1))
}

// The Home reads the register through the shape that fits each question: the counters in one pass over the
// cheques in play, the first cheque to deposit by the in-hand date index with no sort, the notices through
// the bounced cheque and its return. A sequential scan fails; a rep's scope is planned too.
func TestHomeCheques_Statements_UseTheirIndexes(t *testing.T) {
	t.Parallel()
	_, tid := seedChequeCompanies(t)
	ctx := t.Context()
	today := time.Now().UTC().Truncate(24 * time.Hour)
	// a rep's scope: 40 of the company's own leads, each with its history of cheques (200 in every state),
	// never leads the register does not hold, which any index answers by reading nothing
	leads := make([]string, 40)
	for k := range leads {
		leads[k] = pgtest.Company("hl1-", k)
	}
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
		st := pgtest.ShippedStatement(t, "sql/orders_home_figures.sql", name)
		for _, restricted := range []bool{false, true} {
			args := st.Args(t, nil, named(restricted))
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
	t.Parallel()
	owner, tid := seedChequeCompanies(t)
	ctx := t.Context()
	pool := ordersPool(t)
	facts := adapters.NewHomeFacts(pool, pg.NewTransactor(pool))
	today := time.Now().UTC().Truncate(24 * time.Hour)
	// a stale cheque still in hand (dated 200 days ago) is not "to deposit": it can only be handed back (RCV-I7)
	require.NoError(t, adapterstest.AddStaleCheque(ctx, owner, tenancy.ID(tid.String())))
	// a bounce whose 30 notice days ran out 10 days ago is lapsed, not "notice due" for ever; a settled
	// bounce is not open (RCV-I8)
	require.NoError(t, adapterstest.AddLapsedAndSettledBounces(ctx, owner, tenancy.ID(tid.String())))

	got, err := facts.Cheques(tenancy.WithID(ctx, tenancy.ID(tid.String())), tenancy.ID(tid.String()), homefacts.LeadRestriction{}, today)
	require.NoError(t, err)

	counts, err := adapterstest.HomeChequeCounts(ctx, owner, tenancy.ID(tid.String()), cheque.FreshFrom(today))
	require.NoError(t, err)
	inHandDue, deposited, bounced := counts.InHandDue, counts.Deposited, counts.Bounced
	require.Positive(t, inHandDue)
	require.Equal(t, inHandDue, got.ToDeposit.Count, "the stale cheque is not counted")
	require.NotEqual(t, "999999", got.FirstToDeposit.Number, "the stale cheque is never the first to deposit")
	require.Equal(t, deposited, got.InClearing.Count)
	require.Equal(t, bounced, got.BouncedOpen.Count, "the settled bounce is not open")
	require.Equal(t, bounced-1, got.NoticesDue, "every bounced cheque here is a Section 138 return with no notice yet, but the lapsed one")
	require.NotNil(t, got.FirstToDeposit)
	require.NotNil(t, got.FirstNoticeDue)
	// the owner's "cheques bounced" row is the open bounce with the latest date (RCV-M11)
	latest, err := adapterstest.LatestBouncedNumber(ctx, owner, tenancy.ID(tid.String()))
	require.NoError(t, err)
	require.NotNil(t, got.LatestBounced)
	require.Equal(t, latest, got.LatestBounced.Number)
	require.Equal(t, got.FirstNoticeDue.NoticeDueBy, time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -10+30), "the memo date plus 30 days")
	require.True(t, got.FirstToDeposit.StaleOn.Equal(got.FirstToDeposit.ChequeDate.AddDate(0, 3, 0)))
}

// Final review contract Minor 3: a deposit slip reads its cheques by id in one statement (ListChequesByIDs), one probe
// of the primary key (tenant_id, id) per asked id under the custom and the generic plan, as GetReceiptsByIDs does: no
// Seq Scan, no other index, the key always fixing tenant_id.
func TestChequesByIDs_ProbeThePrimaryKey(t *testing.T) {
	t.Parallel()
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
