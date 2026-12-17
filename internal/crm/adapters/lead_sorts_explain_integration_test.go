//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 leads in one statement as the schema owner and reads the plans of
// the SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

package adapters_test

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// leadSortGate is one lead-list statement: the order it walks (for its first-page bound), the index a
// company read walks and the index each member's range walks.
type leadSortGate struct {
	stmt              string
	desc              bool
	company, assignee string
	// memberSorts is the Sort nodes of one member's read: 1 where the planner, pricing an assignee on the
	// table-wide row estimate (a few rows), sorts the member's rows of a partial index instead of walking it
	// in order. The sort sees only that member's rows of that index, never the company.
	memberSorts int
	cursor      func(desc bool) map[string]any
}

func timeCursor(desc bool) map[string]any {
	id := uuid.Max
	if !desc {
		id = uuid.Nil
	}
	return map[string]any{"cursor_time": pagination.FirstPageTime(desc), "cursor_id": id}
}

func idCursor(desc bool) map[string]any {
	if desc {
		return map[string]any{"cursor_id": uuid.Max}
	}
	return map[string]any{"cursor_id": uuid.Nil}
}

func textCursor(desc bool) map[string]any {
	c := timeCursor(desc)
	c["cursor_text"] = pagination.FirstPageText(desc)
	return c
}

func numCursor(desc bool) map[string]any {
	c := timeCursor(desc)
	c["cursor_num"] = pagination.FirstPageNum(desc)
	return c
}

var leadSortGates = []leadSortGate{
	{"CreatedDesc", true, "idx_crm_leads_tenant_created", "idx_crm_leads_tenant_assignee_created", 0, timeCursor},
	{"CreatedAsc", false, "idx_crm_leads_tenant_created", "idx_crm_leads_tenant_assignee_created", 0, timeCursor},
	{"LastContactedDesc", true, "idx_crm_leads_tenant_last_contacted", "idx_crm_leads_assignee_last_contacted", 1, timeCursor},
	{"LastContactedAsc", false, "idx_crm_leads_tenant_last_contacted", "idx_crm_leads_assignee_last_contacted", 1, timeCursor},
	{"LastContactedNullsDesc", true, "idx_crm_leads_tenant_never_contacted", "idx_crm_leads_assignee_never_contacted", 1, idCursor},
	{"LastContactedNullsAsc", false, "idx_crm_leads_tenant_never_contacted", "idx_crm_leads_assignee_never_contacted", 1, idCursor},
	{"NextFollowUpAsc", false, "idx_crm_leads_tenant_next_follow_up", "idx_crm_leads_assignee_next_follow_up", 1, timeCursor},
	{"NextFollowUpNullsAsc", false, "idx_crm_leads_tenant_no_follow_up", "idx_crm_leads_assignee_no_follow_up", 1, idCursor},
	{"NameAsc", false, "idx_crm_leads_tenant_name_key_id", "idx_crm_leads_tenant_assignee_name_key_id", 0, textCursor},
	{"NameDesc", true, "idx_crm_leads_tenant_name_key_id", "idx_crm_leads_tenant_assignee_name_key_id", 0, textCursor},
	{"TemperatureDesc", true, "idx_crm_leads_tenant_temperature_rank", "idx_crm_leads_assignee_temperature_rank", 0, numCursor},
}

// Every lead-list statement is served by the index of its sort, in order, with no Sort node, for the
// company and for each member of an assignee list (the reader runs the statement once per member), under
// the custom plans the reader runs (JoinTxPgxTenantCustomPlans).
func TestLeadSorts_PlansReadTheirIndex(t *testing.T) {
	ctx := t.Context()
	owner := crmSeedOwner(t, "ls")
	// 6 companies x 10,000 leads, each member holding about 1,000 of them; 1 in 5 has no assignee, 3 in 10 were never called, 3 in 5 have no
	// follow-up reminder
	_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id,
			created_at, last_contacted_at, next_follow_up_at)
		SELECT gen_random_uuid(), md5('ls' || (g % 6))::uuid, 'new', (ARRAY['hot','warm','cold','dead'])[1 + g % 4],
		       'Lead ' || md5(g::text), '+9198' || lpad(g::text, 8, '0'),
		       CASE WHEN g % 5 = 0 THEN NULL ELSE md5('la' || (g % 60))::uuid END,
		       now() - (g || ' minutes')::interval,
		       CASE WHEN g % 10 < 7 THEN now() - ((g * 7) % 100000 || ' minutes')::interval END,
		       CASE WHEN g % 5 < 2 THEN now() + ((g * 13) % 50000 || ' minutes')::interval END
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, crmTail("ls", 6), "crm.crm_leads")
	_, err = owner.Exec(ctx, `ANALYZE crm.crm_leads`)
	require.NoError(t, err)
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ls0')::uuid`).Scan(&tenantID))
	var members []string
	for _, i := range []string{"6", "12", "18"} { // three members of company 0
		var m uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('la' || $1::text)::uuid`, i).Scan(&m))
		members = append(members, m.String())
	}

	var rows []pgtest.SortGateRow
	for _, g := range leadSortGates {
		company := leadListNamed(tenantID, g.cursor(g.desc))
		rows = append(rows, pgtest.SortGateRow{
			Name:        "company " + g.stmt,
			Statement:   pgtest.ShippedStatement(t, "sql/crm_lead_lists.sql", "ListCrmLeadsBy"+g.stmt),
			Named:       company,
			Tenant:      tenantID.String(),
			Modes:       []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{g.company},
		})
		// an assignee list runs the statement once per member, the owner arm naming that member
		for i, m := range members {
			scoped := leadListNamed(tenantID, g.cursor(g.desc))
			scoped["owner_restricted"], scoped["owner_member"] = true, uuid.MustParse(m)
			rows = append(rows, pgtest.SortGateRow{
				Name:        fmt.Sprintf("member %d %s", i, g.stmt),
				Statement:   pgtest.ShippedStatement(t, "sql/crm_lead_lists.sql", "ListCrmLeadsBy"+g.stmt),
				Named:       scoped,
				Tenant:      tenantID.String(),
				Modes:       []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: []string{g.assignee},
				WantSorts:   g.memberSorts,
				SortBound:   "one member's rows of the sort's partial index",
			})
		}
	}
	pgtest.SortGate(t, sharedPG.Pool(), rows)
}
