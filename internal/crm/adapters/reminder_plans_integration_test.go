//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 leads and 60,000 reminders as the schema owner and reads the plans of the
// SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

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

// Review G4 final M-14: the Home "my reminders" read must keep its index arms under BOTH plan modes.
// pgx's statement cache switches a query to the generic plan after five executions, and a generic plan
// cannot fold a "$n IS NULL OR ..." catch-all away: the old one-statement list then scanned the
// tenant's whole pending set. The dedicated statement has two plain equality arms (the caller as the
// reminded member, the caller as the custody stand-in), each served by its own partial index.
func TestMyRemindersRead_KeepsBothIndexArmsUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	// 6 companies x 10,000 pending reminders: 400 assignees each, 1 in 20 held for a stand-in
	seedReminderCompanies(t, "r", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, responsible_membership_id)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'pending', now() + (g || ' minutes')::interval, now(),
		       CASE WHEN g % 20 = 0 THEN md5($1::text ||'s' || (g % 40))::uuid END
		FROM generate_series(1, 60000) g`)

	var tenantID, mine uuid.UUID
	require.NoError(t, sharedPG.Pool().QueryRow(ctx, `SELECT md5('rt0')::uuid, md5('rs0')::uuid`).Scan(&tenantID, &mine))

	st := pgtest.ShippedStatement(t, "sql/reminders.sql", "ListMyPendingRemindersPage")
	args := st.Args(t, []any{tenantID}, map[string]any{"mine": mine, "lead_unassigned": false, "page_size": 51})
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
		require.Contains(t, got, "idx_crm_reminders_pending_assignee_due", "%s plan lost the reminded-member arm:\n%s", mode, got)
		require.Contains(t, got, "idx_crm_reminders_pending_responsible_due", "%s plan lost the stand-in arm:\n%s", mode, got)
		require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
	}
}
