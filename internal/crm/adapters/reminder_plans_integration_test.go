//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 leads and 60,000 reminders as the schema owner and reads the plans of the
// SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// Review G4 final M-14, the measured decision for the catch-all list that stays: the general pending
// list (lead / assignee / type filters) keeps its "$n IS NULL OR ..." arms, because each arm only
// narrows a set that is already one company's pending reminders. The gate below pins that the
// tenant predicate alone keeps an INDEX under both plan modes (never a Seq Scan across companies),
// so the cost of a generic plan is bounded by one company's pending set, not the platform's.
// seedReminderCompanies writes, as the schema owner with the foreign keys off (the plan, not the graph,
// is under test), six companies' leads (10,000 each, one in ten unassigned) and runs reminders, an
// INSERT ... SELECT over generate_series(1, 60000) g that files reminder g under company g % 6 and lead
// g % 3000 of the prefix. The leads are seeded too: the lead-scope arm reads crm_leads, and without
// them its plan was priced on whatever that table held when the gate ran. The statistics of both
// tables are gathered as the owner, and the rows, pages and statistics go back after the test.
func seedReminderCompanies(t *testing.T, prefix, reminders string) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	companies := "tenant_id IN (SELECT md5($1::text ||'t' || g)::uuid FROM generate_series(0, 5) g)"
	tail := crmTail(prefix+"t", 6)
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.reminders", Where: companies, Args: []any{prefix}}, tail.Rows("crm.reminders"),
		pgtest.Rows{Table: "crm.crm_leads", Where: companies, Args: []any{prefix}}, tail.Rows("crm.crm_leads"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, created_at)
		SELECT md5($1::text ||'l' || g)::uuid, md5($1::text ||'t' || (g % 6))::uuid, 'new', 'warm', 'Store ' || g, '+9195' || lpad(g::text, 8, '0'),
		       CASE WHEN g % 10 <> 0 THEN md5($1::text ||'a' || (g % 400))::uuid END, now() - (g || ' minutes')::interval
		FROM generate_series(0, 59999) g`, prefix)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, reminders, prefix)
	require.NoError(t, err)
	// beside the long tail of one-lead companies (crmTail), which also gathers both tables' statistics
	pgtest.SeedTail(t, owner, tail, "crm.crm_leads", "crm.reminders")
}

func TestPendingRemindersList_TenantPredicateKeepsAnIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	seedReminderCompanies(t, "g", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'pending', now() + (g || ' minutes')::interval, now()
		FROM generate_series(1, 60000) g`)
	var tenantID uuid.UUID
	require.NoError(t, sharedPG.Pool().QueryRow(ctx, `SELECT md5('gt0')::uuid`).Scan(&tenantID))

	st := pgtest.ShippedStatement(t, "sql/reminders.sql", "ListPendingRemindersPage")
	args := st.Args(t, []any{tenantID}, map[string]any{"lead_unassigned": false, "page_size": 51})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
		got, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
	}
}

// The lead page's closed reminders (sent or cancelled, newest closed first): the read is served by the
// (tenant, lead, closed instant, id) index under a custom AND a generic plan, never a scan of the table.
func TestClosedLeadRemindersRead_UsesItsIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	seedReminderCompanies(t, "c", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, sent_at, marked_sent_by_membership_id)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'sent', now() + (g || ' minutes')::interval, now(), now() - (g || ' minutes')::interval, md5($1::text ||'a' || (g % 400))::uuid
		FROM generate_series(1, 60000) g`)
	var tenantID, leadID uuid.UUID
	require.NoError(t, sharedPG.Pool().QueryRow(ctx, `SELECT md5('ct0')::uuid, md5('cl0')::uuid`).Scan(&tenantID, &leadID))

	st := pgtest.ShippedStatement(t, "sql/reminders.sql", "ListClosedRemindersPageByLead")
	args := st.Args(t, []any{tenantID, leadID}, map[string]any{"page_size": 51})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
		got, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.Contains(t, got, "idx_crm_reminders_tenant_lead_closed", "%s plan does not use the closed-reminders index:\n%s", mode, got)
		require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
	}
}

// The follow-ups worklist reads a company's pending reminders in due order, either way, through the one index
// built for it whatever filter narrows it, an owner through that owner's own partial index, and a member's
// "mine" through the two partial indexes of its arms: no Seq Scan, no Sort for the company. Custom plans: the
// reader runs them (JoinTxPgxTenantCustomPlans).
func TestFollowUps_PlansReadTheirIndex(t *testing.T) {
	ctx := t.Context()
	// 6 companies x 10,000 pending reminders: 400 assignees each, 1 in 20 held for a stand-in
	seedReminderCompanies(t, "r", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, responsible_membership_id)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'pending', now() + (g || ' minutes')::interval, now(),
		       CASE WHEN g % 20 = 0 THEN md5($1::text ||'s' || (g % 40))::uuid END
		FROM generate_series(1, 60000) g`)
	var tenantID, mine, owner, lead uuid.UUID
	var rep uuid.UUID // a rep who holds 3 leads of company 0 (402, 1602, 2802), 60 pending reminders of its 10,000
	require.NoError(t, sharedPG.Pool().QueryRow(ctx, `SELECT md5('rt0')::uuid, md5('rs0')::uuid, md5('ra0')::uuid, md5('rl0')::uuid`).Scan(&tenantID, &mine, &owner, &lead))
	require.NoError(t, sharedPG.Pool().QueryRow(ctx, `SELECT md5('ra2')::uuid`).Scan(&rep))

	named := func(desc bool, over map[string]any) map[string]any {
		out := map[string]any{
			"tenant_id": tenantID, "page_size": 51,
			"cursor_time": pagination.FirstPageTime(desc), "cursor_id": uuid.Nil,
		}
		if desc {
			out["cursor_id"] = uuid.Max
		}
		maps.Copy(out, over)
		return out
	}
	var rows []pgtest.SortGateRow
	for _, st := range []struct {
		name string
		desc bool
	}{{"ListFollowUpsByDueAsc", false}, {"ListFollowUpsByDueDesc", true}} {
		for _, c := range []struct {
			name    string
			over    map[string]any
			indexes []string
			sorts   int
		}{
			{"no filter", nil, []string{"idx_crm_reminders_tenant_pending_due"}, 0},
			{"a type", map[string]any{"types": []string{"manual"}}, []string{"idx_crm_reminders_tenant_pending_due"}, 0},
			{"a lead set", map[string]any{"lead_ids": []uuid.UUID{lead}}, []string{"idx_crm_reminders_tenant_lead_due"}, 1},
			{"mine", map[string]any{"mine": mine}, []string{"idx_crm_reminders_pending_assignee_due", "idx_crm_reminders_pending_responsible_due"}, 1},
		} {
			rows = append(rows, pgtest.SortGateRow{
				Name:      st.name + " " + c.name,
				Statement: pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", st.name),
				Named:     named(st.desc, c.over), Tenant: tenantID.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: c.indexes, WantSorts: c.sorts,
				SortBound: "one lead's pending reminders, or the member's own and the ones held for them: never the company",
			})
		}
	}
	// a caller with a lead scope reads the scope's leads first and their pending reminders, sorted (a scope's pending
	// set is few), never the company's pending set in due order with the scope as a filter (9,940 of 10,000 removed)
	for _, st := range []struct {
		name string
		desc bool
	}{{"ListScopedFollowUpsByDueAsc", false}, {"ListScopedFollowUpsByDueDesc", true}} {
		// a rep reads its leads (assignee index), then their reminders by lead (lead index). A scope that resolves to nobody
		// has no row: the adapter answers an empty page without a statement (TestListFollowUps_ScopeOfNobodyRunsNoStatement).
		rows = append(rows, pgtest.SortGateRow{
			Name: st.name + " a rep", Statement: pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", st.name),
			Named: named(st.desc, map[string]any{"lead_assignees": []uuid.UUID{rep}}), Tenant: tenantID.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{"idx_crm_leads_tenant_assignee", "idx_crm_reminders_tenant_lead_due"}, WantSorts: 1, SortBound: "the pending reminders of the scope's leads",
		})
	}
	// the pool is its own arm: the company's pending reminders walked in due order, each kept when its lead is in the pool
	for _, st := range []struct {
		name string
		desc bool
	}{{"ListPoolFollowUpsByDueAsc", false}, {"ListPoolFollowUpsByDueDesc", true}} {
		rows = append(rows, pgtest.SortGateRow{
			Name: st.name, Statement: pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", st.name),
			Named: named(st.desc, nil), Tenant: tenantID.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
			// a nested loop: each reminder of the due-order walk probes its lead by key, no hash join over the company's pending set
			WantIndexes: []string{"crm_leads_pkey", "idx_crm_reminders_tenant_pending_due"},
		})
	}
	pgtest.SortGate(t, sharedPG.Pool(), rows)
	// an owner's reminders: that owner's own index range, however the planner prices the owner (it may read the range and
	// sort it), never the company's
	for _, name := range []string{"ListFollowUpsByDueAsc", "ListFollowUpsByDueDesc"} {
		desc := strings.HasSuffix(name, "Desc")
		row := pgtest.SortGateRow{
			Name: name + " an owner", Statement: pgtest.ShippedStatement(t, "sql/crm_follow_ups.sql", name),
			Named: named(desc, map[string]any{"owner": owner}), Tenant: tenantID.String(), WantIndexes: []string{"idx_crm_reminders_pending_assignee_due"},
		}
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			requireMemberRangeOnly(t, memberRead{"assigned_to_membership_id", row, owner.String()})
		})
	}
}
