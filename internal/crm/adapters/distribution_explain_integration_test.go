//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 20,000 leads, their picks and another company's waiting leads as the schema owner, copied from one real
// row, and reads the plan of the SHIPPED statement text; the repositories write one aggregate at a time.

package adapters_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The cap's count runs inside the rules lock on every routed lead. Beside a company with 20,000 picked and assigned leads and a
// hundred still waiting, the picks are read from the waiting leads by primary key, never from the picks' whole history.
func TestCountOpenLeadsByMember_ReadsPicksOfTheWaitingLeadsOnly(t *testing.T) {
	ctx := t.Context()
	pool := crmRepoFixture(t)
	tid, member := uuid.MustParse(ids.NewV7().String()), uuid.NewString()
	l := manualLeadFor(t, tenant.ID(tid.String()), crmlead.Profile{ContactName: "Plan", PhoneE164: "+919876509999"})
	require.NoError(t, adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool)).Add(ctx, l))

	// Another company's waiting leads: the planner takes company and "unassigned" as independent, so it then expects thousands
	// of this company's leads to be waiting. The probe by primary key must not rest on that estimate.
	other := uuid.NewString()
	seeded := "tenant_id IN ('" + tid.String() + "', '" + other + "')"
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.distribution_picks", Where: seeded}, pgtest.Rows{Table: "crm.crm_leads", Where: seeded})
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	var cols string // every column but the generated ones, which take no value
	require.NoError(t, owner.QueryRow(ctx, `SELECT string_agg(quote_ident(column_name), ', ' ORDER BY ordinal_position) FROM information_schema.columns
		WHERE table_schema = 'crm' AND table_name = 'crm_leads' AND is_generated = 'NEVER'`).Scan(&cols))
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (`+cols+`)
		SELECT `+"n."+strings.ReplaceAll(cols, ", ", ", n.")+` FROM crm.crm_leads t, generate_series(1, 20000) g, LATERAL jsonb_populate_record(NULL::crm.crm_leads, to_jsonb(t) || jsonb_build_object(
		  'id', md5($1::text || g)::uuid, 'phone_e164', '+9170' || lpad(g::text, 8, '0'),
		  'assignee_membership_id', CASE WHEN g > 100 THEN $2::uuid END)) n
		WHERE t.tenant_id = $1::uuid`, tid, member)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (`+cols+`)
		SELECT `+"n."+strings.ReplaceAll(cols, ", ", ", n.")+` FROM crm.crm_leads t, generate_series(1, 5000) g, LATERAL jsonb_populate_record(NULL::crm.crm_leads, to_jsonb(t) || jsonb_build_object(
		  'id', md5($2::text || g)::uuid, 'tenant_id', $2::uuid, 'phone_e164', '+9171' || lpad(g::text, 8, '0'), 'assignee_membership_id', NULL)) n
		WHERE t.id = $1::uuid`, l.ID().String(), other)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.distribution_picks (tenant_id, lead_id, member, rule_index, picked_at)
		SELECT $1::uuid, md5($1::text || g)::uuid, $2::uuid, 0, now() FROM generate_series(1, 20000) g`, tid, member)
	require.NoError(t, err)
	sharedPG.Analyze(t, "crm.crm_leads", "crm.distribution_picks")

	st := pgtest.ShippedStatement(t, "sql/distribution.sql", "CountOpenLeadsByMember")
	args := st.Args(t, nil, map[string]any{"tenant_id": tid, "members": []string{member}})
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rlstest.SetSessionTenant(t, ctx, tx, tid.String())
	plan, err := st.Analyze(ctx, tx, args...)
	require.NoError(t, err)
	t.Log(plan)
	require.Contains(t, pgtest.IndexNames(plan), "distribution_picks_pkey", plan)
	require.Contains(t, plan, "(lead_id = l.id)", "the picks are probed lead by lead: %s", plan)
}
