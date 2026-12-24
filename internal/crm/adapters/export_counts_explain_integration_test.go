//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:sql-contract — the export accept's capped count on real Postgres under RLS.

package adapters_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
)

// The count an export accept runs before it stores a request stops at the cap on an index: no scan of the
// table and no sort, for the company and for a member's own leads.
func TestLeadsCounts_ReadTheListIndexesUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	member := uuid.NewString()
	var leads []crmtest.Lead
	for k := range 5 {
		for i := range 200 {
			l := crmtest.Lead{TenantID: pgtest.Company("ec", k), Name: fmt.Sprintf("Lead %d", i), Phone: fmt.Sprintf("+9198%d%07d", k, i)}
			if i%10 == 0 {
				l.Assignee = member
			}
			leads = append(leads, l)
		}
	}
	crmtest.SeedLeads(ctx, t, crmRepoFixture(t), leads...)
	owner := crmSeedOwner(t, "ec")
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "ec", From: 5, To: 5004, Each: 1, Like: pgtest.Company("ec", 0)}, "crm.crm_leads")

	company := pgtest.Company("ec", 1)
	st := pgtest.ShippedStatement(t, "sql/crm_lead_lists.sql", "CountLeadsCapped")
	for _, restricted := range []bool{false, true} {
		params := map[string]any{
			"tenant_id": company, "row_cap": tablehttp.MaxExportRows + 1, "missing": "",
			"source_set": false, "want_purchased": false, "want_manual": false, "want_imported": false,
			"no_follow_up": false, "has_phone": false, "has_gst_flag": false, "has_drug_licence_flag": false,
			"owner_restricted": restricted, "owner_pool": false,
		}
		if restricted {
			params["owner_members"] = []string{member}
		}
		args := st.Args(t, nil, params)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := crmRepoFixture(t).Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, dbtx, tenancy.ID(company))
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(context.WithoutCancel(ctx)))
			require.NoError(t, err)
			what := fmt.Sprintf("%s plan (restricted=%v):\n%s", mode, restricted, got)
			require.Contains(t, got, `"Node Type": "Limit"`, what)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, what)
			require.NotContains(t, got, `Sort"`, what)
			require.NotEmpty(t, pgtest.IndexNames(got), what)
		}
	}
}
