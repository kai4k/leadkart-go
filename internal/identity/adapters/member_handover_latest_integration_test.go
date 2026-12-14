//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:serial — the plan gate seeds rows in the table later gates read statistics of.
// arch-test:raw-sql-justified — seeds 30,000 handovers in one statement as the schema owner and reads the plans
// of the SHIPPED statement text (read out of the sqlc file); the repositories insert one aggregate at a time.
//
// SQL-CONTRACT COVERAGE (ADR 0077): the member list's "Work waiting" flag reads the latest handover of a
// whole page of members in two statements, each served by its own index.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// A page of members: the latest handover of each that has one (the newest of two), its results
// attached, nothing for a member who never left, nothing from another company.
func TestMemberHandoverPG_LatestOfAPage(t *testing.T) {
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	store := adapters.NewMemberHandoverPG(pool, tx)
	tnA, tnB := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()
	ctxA := tenancy.WithID(t.Context(), tenancy.ID(tnA.String()))

	first, _ := seedHistoryMember(t, persons, members, tnA)
	second, _ := seedHistoryMember(t, persons, members, tnA)
	stayed, _ := seedHistoryMember(t, persons, members, tnA)
	lead, _ := seedHistoryMember(t, persons, members, tnA)
	at := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

	old, newest, other := ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()
	for _, h := range []command.HandoverRecord{
		{ID: old, TenantID: tnA, MembershipID: first, RequestedBy: lead, Reason: "first stint", WorkTo: membership.HandoverToManager, WorkTarget: lead, At: at},
		{ID: newest, TenantID: tnA, MembershipID: first, RequestedBy: lead, Reason: "second stint", WorkTo: membership.HandoverToAuto, WorkTarget: lead, At: at.Add(time.Hour)},
		{ID: other, TenantID: tnA, MembershipID: second, RequestedBy: lead, Reason: "left", WorkTo: membership.HandoverToManager, WorkTarget: lead, At: at},
	} {
		require.NoError(t, store.Insert(ctxA, h))
	}
	for _, r := range []command.HandoverResult{
		{HandoverID: newest, TenantID: tnA, Kind: command.HandoverKindLeads, Target: lead, Chosen: "auto", Assigned: 5, At: at},
		{HandoverID: newest, TenantID: tnA, Kind: command.HandoverKindTasks, Chosen: "fallback", Remaining: 2, At: at},
		{HandoverID: other, TenantID: tnA, Kind: command.HandoverKindLeads, Target: lead, Chosen: "manager", Assigned: 1, At: at},
	} {
		stored, err := store.InsertResult(ctxA, r)
		require.NoError(t, err)
		require.True(t, stored)
	}

	got, err := store.LatestOf(ctxA, tnA, []membership.ID{first, second, stayed})
	require.NoError(t, err)
	require.Len(t, got, 2, "only the members that have a handover")
	require.Equal(t, newest, got[first].ID, "the newest of two handovers")
	require.Len(t, got[first].Results, 2)
	require.Equal(t, query.HandoverNeedsOwner, got[first].StatusAt(at.Add(2*time.Hour)), "tasks stayed behind")
	require.Equal(t, at.Add(time.Hour), got[first].CreatedAt.UTC())
	require.True(t, got[first].LastRetryAt.IsZero(), "never retried")
	require.Equal(t, other, got[second].ID)
	require.Len(t, got[second].Results, 1, "each handover keeps its own results")
	require.NotContains(t, got, stayed)

	// LVR-I4: a retry is a row of its own and the latest reads carry when it was made; LVR-M6: a hand-over
	// names exactly one actor
	require.NoError(t, store.InsertRetry(ctxA, command.HandoverRetry{ID: ids.NewV7().String(), HandoverID: newest, TenantID: tnA, RequestedBy: lead, At: at.Add(3 * time.Hour)}))
	retried, err := store.Latest(ctxA, tnA, first)
	require.NoError(t, err)
	require.Equal(t, at.Add(3*time.Hour), retried.LastRetryAt.UTC())
	require.Error(t, store.Insert(ctxA, command.HandoverRecord{ID: ids.NewV7().String(), TenantID: tnA, MembershipID: stayed, Reason: "nobody", WorkTo: membership.HandoverToManager, At: at}),
		"a hand-over with neither the admin nor an operator is refused by the CHECK")

	none, err := store.LatestOf(tenancy.WithID(t.Context(), tenancy.ID(tnB.String())), tnB, []membership.ID{first, second})
	require.NoError(t, err)
	require.Empty(t, none, "another company sees nothing")
	empty, err := store.LatestOf(ctxA, tnA, nil)
	require.NoError(t, err)
	require.Empty(t, empty)
}

// The page's handover reads are served by their indexes under a custom AND a generic plan, in a table
// of 30,000 handovers over 20 companies: never a scan of either table.
func TestLatestMemberHandovers_UseTheirIndexesUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	seeded := `tenant_id IN (SELECT md5('hx' || g)::uuid FROM generate_series(0, 19) g)`
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one row of
	// each table, copied from company 0
	tail := pgtest.Tail{Seed: "hx", From: 20, To: 5019, Each: 1, Like: pgtest.Company("hx", 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "identity.member_handover_retries", Where: seeded}, tail.Rows("identity.member_handover_retries"),
		pgtest.Rows{Table: "identity.member_handover_results", Where: seeded}, tail.Rows("identity.member_handover_results"),
		pgtest.Rows{Table: "identity.member_handovers", Where: seeded}, tail.Rows("identity.member_handovers"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// 20 companies x 1,500 handovers over 1,000 members each (a few left twice)
	_, err = owner.Exec(ctx, `INSERT INTO identity.member_handovers (id, tenant_id, membership_id, created_by_membership_id, reason, work_to, created_at)
		SELECT md5('hh' || g)::uuid, md5('hx' || (g % 20))::uuid, md5('hm' || (g % 20) || '-' || (g % 1000))::uuid,
		       md5('ha' || (g % 20))::uuid, 'Left', 'manager', now() - (g || ' minutes')::interval
		FROM generate_series(1, 30000) g`)
	require.NoError(t, err)
	// one hand-over in ten was retried once (LVR-I4): the latest reads carry when
	_, err = owner.Exec(ctx, `INSERT INTO identity.member_handover_retries (id, handover_id, tenant_id, created_by_membership_id, created_at)
		SELECT md5('hr' || g)::uuid, md5('hh' || g)::uuid, md5('hx' || (g % 20))::uuid, md5('ha' || (g % 20))::uuid, now()
		FROM generate_series(1, 30000) g WHERE g % 10 = 0`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE identity.member_handover_retries`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO identity.member_handover_results (handover_id, tenant_id, kind, chosen, assigned, remaining, created_at)
		SELECT md5('hh' || g)::uuid, md5('hx' || (g % 20))::uuid, k, 'manager', 3, 0, now()
		FROM generate_series(1, 30000) g, unnest(ARRAY['leads', 'tasks']) k`)
	require.NoError(t, err)
	// the tail, then every table analysed
	pgtest.SeedTail(t, owner, tail, "identity.member_handovers", "identity.member_handover_retries", "identity.member_handover_results")

	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('hx0')::uuid`).Scan(&tenantID))
	members := make([]string, 0, 50)
	rows, err := owner.Query(ctx, `SELECT md5('hm0-' || (g % 1000))::text::uuid FROM generate_series(20, 1000, 20) g LIMIT 50`)
	require.NoError(t, err)
	for rows.Next() {
		var id uuid.UUID
		require.NoError(t, rows.Scan(&id))
		members = append(members, id.String())
	}
	require.NoError(t, rows.Err())
	require.NotEmpty(t, members)
	handovers := []string{uuid.NewString(), uuid.NewString()}

	latest := []string{"idx_member_handover_retries_handover", "idx_member_handovers_member"} // the handover, then its latest retry
	for _, tc := range []struct {
		name, query, arg string
		indexes          []string
		args             map[string]any
	}{
		{"the latest handovers of a page", "ListLatestMemberHandovers", "membership_ids", latest, map[string]any{"membership_ids": members}},
		{"their results", "ListMemberHandoverResultsOf", "handover_ids", []string{"member_handover_results_pkey"}, map[string]any{"handover_ids": handovers}},
		// LVR-M5: the leaver's detail page and the results subscriber read one member's latest handover
		// and one handover's results
		{"one member's latest handover", "GetLatestMemberHandover", "membership_id", latest, map[string]any{"membership_id": members[0]}},
		{"one handover's results", "ListMemberHandoverResults", "handover_id", []string{"member_handover_results_pkey"}, map[string]any{"handover_id": handovers[0]}},
	} {
		st := pgtest.ShippedStatement(t, "sql/member_handovers.sql", tc.query)
		args := st.Args(t, nil, map[string]any{"tenant_id": tenantID.String(), tc.arg: tc.args[tc.arg]})
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
			"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
		} {
			tx, err := sharedPG.Pool().Begin(ctx)
			require.NoError(t, err)
			got, err := plan(tx)
			require.NoError(t, tx.Rollback(ctx))
			require.NoError(t, err)
			require.Equal(t, tc.indexes, pgtest.IndexNames(got), "%s (%s) plan:\n%s", tc.name, mode, got)
			require.NotContains(t, got, "Seq Scan", "%s (%s) scans the table", tc.name, mode)
			// each listed member / handover is a range of its own (lane ST): the key column is fixed in the
			// index condition, never the company's rows filtered by it
			pgtest.ParsePlan(t, got).Walk(func(n pgtest.PlanNode) {
				if fixed, ok := map[string]string{"idx_member_handovers_member": "membership_id = ", "member_handover_results_pkey": "handover_id = ", "idx_member_handover_retries_handover": "handover_id = "}[n.IndexName]; ok {
					require.Contains(t, n.IndexCond, fixed, "%s (%s) reads %s without its key fixed:\n%s", tc.name, mode, n.IndexName, got)
				}
			})
		}
	}
}
