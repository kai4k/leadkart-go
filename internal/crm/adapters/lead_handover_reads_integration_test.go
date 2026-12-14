//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 leads, their assignment history and 30,000 reminders in
// single statements as the schema owner and reads the plans of the SHIPPED statement text (read out of
// the sqlc file); the repositories insert one aggregate at a time.

package adapters_test

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// seedHandoverBook seeds 6 companies x 10,000 leads over 40 members, each lead with the history row of
// its one assignment (most of the table: no batch), and in company 0 a hand-over of 2,000 leads whose
// rows share one batch id and took each lead from the leaver (company 1 reuses the batch id for 100
// leads, so a read that forgot the company would find them); and 30,000 pending reminders spread over
// the members, 300 of them the leaver's on leads other members hold. Inserts only (no update leaves
// dead rows behind for the gates that run later). It returns company 0, the batch, the leaver and
// five candidates.
func seedHandoverBook(t *testing.T, seed string) (company, batch, leaver uuid.UUID, cands []string) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	// the seed goes back with its pages and statistics: the plan gates that run later see the tables as they were
	seeded := `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 5) g)`
	tail := crmTail(seed, 6)
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.reminders", Where: seeded, Args: []any{seed}}, tail.Rows("crm.reminders"),
		pgtest.Rows{Table: "crm.assignment_history", Where: seeded, Args: []any{seed}}, tail.Rows("crm.assignment_history"),
		pgtest.Rows{Table: "crm.crm_leads", Where: seeded, Args: []any{seed}}, tail.Rows("crm.crm_leads"))
	t.Cleanup(func() {
		done := context.WithoutCancel(ctx)
		_ = owner.Close(done)
	})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, source_purchase_id, assignee_membership_id, created_at)
		SELECT md5($1::text || 'lead' || g)::uuid, md5($1::text || (g % 6))::uuid, 'new', 'warm', 'Lead ' || g, '+9195' || lpad(g::text, 8, '0'),
		       gen_random_uuid(), md5($1::text || 'assignee' || (g % 40))::uuid, now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`, seed)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.assignment_history (id, tenant_id, lead_id, previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id, reason, assigned_at, batch_id)
		SELECT gen_random_uuid(), md5($1::text || (g % 6))::uuid, md5($1::text || 'lead' || g)::uuid,
		       CASE WHEN (g % 6 = 0 AND g % 30 = 0) OR (g % 6 = 1 AND g % 600 = 1) THEN md5($1::text || 'leaver')::uuid END,
		       md5($1::text || 'assignee' || (g % 40))::uuid, md5($1::text || 'admin')::uuid, 'assigned', now() - (g || ' minutes')::interval,
		       CASE WHEN (g % 6 = 0 AND g % 30 = 0) OR (g % 6 = 1 AND g % 600 = 1) THEN md5($1::text || 'handover')::uuid END
		FROM generate_series(1, 60000) g`, seed)
	require.NoError(t, err)
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || '0')::uuid, md5($1::text || 'handover')::uuid, md5($1::text || 'leaver')::uuid`, seed).Scan(&company, &batch, &leaver))
	_, err = owner.Exec(ctx, `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
		SELECT gen_random_uuid(), md5($1::text || (g % 6))::uuid, md5($1::text || 'lead' || g)::uuid,
		       CASE WHEN g % 100 = 0 THEN md5($1::text || 'leaver')::uuid ELSE md5($1::text || 'assignee' || (g % 40))::uuid END,
		       'manual', 'pending', now() + (g || ' minutes')::interval, now()
		FROM generate_series(1, 30000) g`, seed)
	require.NoError(t, err)
	// beside the long tail of one-lead companies (crmTail), which also gathers the three tables' statistics
	pgtest.SeedTail(t, owner, tail, "crm.crm_leads", "crm.assignment_history", "crm.reminders")
	for i := range 5 {
		var c uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'assignee' || $2::int)::uuid`, seed, i*6).Scan(&c))
		cands = append(cands, c.String())
	}
	return company, batch, leaver, cands
}

// LVR-I5, LVR-I7, LVR-M5: every read of a hand-over of leads is exactly its own indexes under a custom
// AND a generic plan (no other index of either table stands in, no sequential scan), in companies of
// 10,000 leads whose history is mostly single assignments.
func TestHandoverLeadReads_UseTheirIndexesUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	company, batch, leaver, cands := seedHandoverBook(t, "hx")
	// a reminder's lead is one probe by id, by one of exactly the two unique keys that start with it
	// (leadByIDKeys: the package's one rule for every read of leads by id, review FG-M3)
	cases := map[string]struct {
		want      []string
		leadProbe bool
	}{
		"HandoverLeadLoads":                  {[]string{"idx_assignment_history_tenant_assignee_assigned", "idx_crm_leads_tenant_assignee"}, false},
		"HandoverLeadBatch":                  {[]string{"idx_assignment_history_tenant_batch"}, false},
		"HandoverRemindersOnOthersLeads":     {[]string{"idx_crm_reminders_pending_assignee_due"}, true},
		"HandoverRemindersLeftOnOthersLeads": {[]string{"idx_crm_reminders_pending_assignee_due"}, true},
	}
	named := map[string]any{
		"tenant_id": company, "members": cands, "batch_id": batch, "from_member": leaver, "receivers": cands,
		"member": leaver, "page_size": 200,
	}
	for name, c := range cases {
		st := pgtest.ShippedStatement(t, "sql/handover.sql", name)
		args := st.Args(t, nil, named)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
			"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
		} {
			tx, err := sharedPG.Pool().Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, tx, company.String())
			got, err := plan(tx)
			require.NoError(t, tx.Rollback(ctx))
			require.NoError(t, err)
			used := pgtest.IndexNames(got)
			probes := slices.DeleteFunc(slices.Clone(used), func(ix string) bool { return !slices.Contains(leadByIDKeys, ix) })
			require.Equal(t, c.want, slices.DeleteFunc(used, func(ix string) bool { return slices.Contains(leadByIDKeys, ix) }), "%s %s plan:\n%s", name, mode, got)
			if c.leadProbe {
				require.Len(t, probes, 1, "%s %s: the lead is one probe by one of its id keys:\n%s", name, mode, got)
			} else {
				require.Empty(t, probes, "%s %s reads leads by id:\n%s", name, mode, got)
			}
			require.NotContains(t, got, "Seq Scan", "%s %s plan scans a whole table", name, mode)
		}
	}
}

// The reads answer what the rows say: the batch's moves from the leaver and the first receiver among
// the plan's receivers, every candidate's open leads, the leaver's reminders on others' leads (each with
// that lead's holder) and what stays with the leaver.
func TestHandoverLeadReads_AnswerWhatTheRowsSay(t *testing.T) {
	ctx := t.Context()
	company, batch, leaver, cands := seedHandoverBook(t, "hr")
	pool := sharedPG.Pool()
	reads := adapters.NewHandoverReadsPG(pool, pg.NewTransactor(pool))
	tid := tenant.ID(company.String())

	b, err := reads.LeadBatch(ctx, tid, batch.String(), leaver.String(), cands)
	require.NoError(t, err)
	require.Equal(t, 2000, b.Moved, "the batch's rows of this company that took a lead from the leaver")
	require.Contains(t, cands, b.FirstReceiver)
	none, err := reads.LeadBatch(ctx, tid, batch.String(), leaver.String(), []string{uuid.NewString()})
	require.NoError(t, err)
	require.Empty(t, none.FirstReceiver, "nobody outside the receivers is a first receiver")

	loads, err := reads.LeadLoads(ctx, tid, cands)
	require.NoError(t, err)
	require.Len(t, loads, len(cands))
	for _, c := range cands {
		require.Positive(t, loads[c].Open, "candidate %s holds open leads", c)
		require.False(t, loads[c].LastAssignedAt.IsZero(), "candidate %s was given a lead", c)
	}

	held, err := reads.RemindersOnOthersLeads(ctx, tid, leaver.String(), 1000)
	require.NoError(t, err)
	require.Len(t, held, 100, "the leaver's reminders in this company, all on leads others hold")
	for _, h := range held {
		require.NotEmpty(t, h.LeadOwner)
	}
	left, err := reads.LeadsLeftWith(ctx, tid, leaver.String())
	require.NoError(t, err)
	require.Equal(t, 100, left, "the leaver holds no lead, and their 100 reminders on others' leads stay counted")
}
