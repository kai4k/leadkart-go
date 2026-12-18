//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 leads in one statement as the schema owner and reads the plans of
// the SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

package adapters_test

import (
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// leadSortGate is one lead-list statement: the order it walks (for its first-page bound), the index a
// company read walks and the index each member's range walks.
type leadSortGate struct {
	stmt              string
	desc              bool
	company, assignee string
	// city and stage are the indexes a company read filtered to one city key or one stage walks in this sort's order (N1): the filter is the
	// index's second column, so a page is the first rows of that range, never a Sort of the filter's matches.
	city, stage string
	// nullableSegment marks a read of a partial index (a nullable sort's segment). One member's read of it
	// either walks the index in order or, when the planner prices the member at fewer rows than the page (it
	// prices an assignee on the table-wide estimate, which a different ANALYZE sample moves), reads that
	// member's rows of the index and sorts them. Which it picks is the planner's cost call, so the gate states
	// the bound that holds either way (requireMemberRangeOnly) instead of a Sort count.
	nullableSegment bool
	cursor          func(desc bool) map[string]any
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
	{"CreatedDesc", true, "idx_crm_leads_tenant_created", "idx_crm_leads_tenant_assignee_created", "idx_crm_leads_tenant_city_key", "idx_crm_leads_stage_created", false, timeCursor},
	{"CreatedAsc", false, "idx_crm_leads_tenant_created", "idx_crm_leads_tenant_assignee_created", "idx_crm_leads_tenant_city_key", "idx_crm_leads_stage_created", false, timeCursor},
	{"LastContactedDesc", true, "idx_crm_leads_tenant_last_contacted", "idx_crm_leads_assignee_last_contacted", "idx_crm_leads_city_last_contacted", "idx_crm_leads_stage_last_contacted", true, timeCursor},
	{"LastContactedAsc", false, "idx_crm_leads_tenant_last_contacted", "idx_crm_leads_assignee_last_contacted", "idx_crm_leads_city_last_contacted", "idx_crm_leads_stage_last_contacted", true, timeCursor},
	{"LastContactedNullsDesc", true, "idx_crm_leads_tenant_never_contacted", "idx_crm_leads_assignee_never_contacted", "idx_crm_leads_city_never_contacted", "idx_crm_leads_stage_never_contacted", true, idCursor},
	{"LastContactedNullsAsc", false, "idx_crm_leads_tenant_never_contacted", "idx_crm_leads_assignee_never_contacted", "idx_crm_leads_city_never_contacted", "idx_crm_leads_stage_never_contacted", true, idCursor},
	{"NextFollowUpAsc", false, "idx_crm_leads_tenant_next_follow_up", "idx_crm_leads_assignee_next_follow_up", "idx_crm_leads_city_next_follow_up", "idx_crm_leads_stage_next_follow_up", true, timeCursor},
	{"NextFollowUpNullsAsc", false, "idx_crm_leads_tenant_no_follow_up", "idx_crm_leads_assignee_no_follow_up", "idx_crm_leads_city_no_follow_up", "idx_crm_leads_stage_no_follow_up", true, idCursor},
	{"NameAsc", false, "idx_crm_leads_tenant_name_key_id", "idx_crm_leads_tenant_assignee_name_key_id", "idx_crm_leads_city_name_key", "idx_crm_leads_stage_name_key", false, textCursor},
	{"NameDesc", true, "idx_crm_leads_tenant_name_key_id", "idx_crm_leads_tenant_assignee_name_key_id", "idx_crm_leads_city_name_key", "idx_crm_leads_stage_name_key", false, textCursor},
	{"TemperatureDesc", true, "idx_crm_leads_tenant_temperature_rank", "idx_crm_leads_assignee_temperature_rank", "idx_crm_leads_city_temperature_rank", "idx_crm_leads_stage_temperature_rank", false, numCursor},
}

// Every lead-list statement is served by the index of its sort, in order, with no Sort node, for the
// company and for each member of an assignee list (the reader runs the statement once per member), under
// the custom plans the reader runs (JoinTxPgxTenantCustomPlans).
func TestLeadSorts_PlansReadTheirIndex(t *testing.T) {
	ctx := t.Context()
	owner := crmSeedOwner(t, "ls")
	// 6 companies x 10,000 leads, each member holding about 1,000 of them, each of the 6 stages and 8 cities about 1 in 6 and 1 in 8 of every company (stage and city follow g / 6, not the company g % 6, so every company holds every one: the rows below assert a non-empty range, MinRows) (a filter that matches a page or two is a Sort the planner may rightly choose; the gate is for a filter that matches many pages); 1 in 5 has no assignee, 3 in 10 were never called, 3 in 5 have no
	// follow-up reminder
	_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id,
			created_at, last_contacted_at, next_follow_up_at, city)
		SELECT gen_random_uuid(), md5('ls' || (g % 6))::uuid, (ARRAY['new','contacted','interested','negotiation','converted','lost'])[1 + (g / 6) % 6], (ARRAY['hot','warm','cold','dead'])[1 + g % 4],
		       'Lead ' || md5(g::text), '+9198' || lpad(g::text, 8, '0'),
		       CASE WHEN g % 5 = 0 THEN NULL ELSE md5('la' || (g % 60))::uuid END,
		       now() - (g || ' minutes')::interval,
		       CASE WHEN g % 10 < 7 THEN now() - ((g * 7) % 100000 || ' minutes')::interval END,
		       CASE WHEN g % 5 < 2 THEN now() + ((g * 13) % 50000 || ' minutes')::interval END,
		       'City ' || ((g / 6) % 8)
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
	var nullable []memberRead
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
			row := pgtest.SortGateRow{
				Name:        fmt.Sprintf("member %d %s", i, g.stmt),
				Statement:   pgtest.ShippedStatement(t, "sql/crm_lead_lists.sql", "ListCrmLeadsBy"+g.stmt),
				Named:       scoped,
				Tenant:      tenantID.String(),
				Modes:       []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: []string{g.assignee},
			}
			if g.nullableSegment {
				nullable = append(nullable, memberRead{"assignee_membership_id", row, m})
				continue
			}
			rows = append(rows, row)
		}
	}
	// The filters a rep types most, on the default sort: each reads the index of its own column, never the company's
	// leads in created order with the filter applied after (a filter that matches nothing would read them all).
	for _, fc := range []struct {
		name  string
		over  map[string]any
		index string
		sorts int
		bound string
	}{
		{"city that matches nothing", map[string]any{"cities": []string{"nowhere"}}, "idx_crm_leads_tenant_city_key", 0, ""},
		{"stage that matches nothing", map[string]any{"stages": []string{"nowhere"}}, "idx_crm_leads_stage_created", 0, ""},
	} {
		over := map[string]any{}
		for k, v := range timeCursor(true) {
			over[k] = v
		}
		for k, v := range fc.over {
			over[k] = v
		}
		rows = append(rows, pgtest.SortGateRow{
			Name:        "filter " + fc.name,
			Statement:   pgtest.ShippedStatement(t, "sql/crm_lead_lists.sql", "ListCrmLeadsByCreatedDesc"),
			Named:       leadListNamed(tenantID, over),
			Tenant:      tenantID.String(),
			Modes:       []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{fc.index},
			WantSorts:   fc.sorts,
			SortBound:   fc.bound,
			SortRows:    pgtest.SortRowsCeiling,
		})
	}
	// Every sort under each filter the list names an index for (N1): one city, and each stage. A page of any of them is the first rows of
	// the walk of that filter's index in the sort's order, under the LIMIT, with no Sort. Several cities are read one city at a time and
	// merged (TestLeadList_SeveralCitiesAreMergedOneCityAtATime), so each of those reads is the one-city row; several stages with no city
	// likewise, one stage at a time.
	for _, g := range leadSortGates {
		filters := []struct {
			name  string
			over  map[string]any
			index string
		}{{"city", map[string]any{"cities": []string{"city 7"}}, g.city}}
		for _, s := range []crmlead.Stage{crmlead.StageNew, crmlead.StageContacted, crmlead.StageInterested, crmlead.StageNegotiation, crmlead.StageConverted, crmlead.StageLost} {
			index := g.stage
			if s == crmlead.StageLost && strings.HasPrefix(g.stmt, "Created") {
				index = "idx_crm_leads_lost_created" // the lost view's partial index, smaller than the stage's: the planner reads it
			}
			if s == crmlead.StageConverted && strings.HasPrefix(g.stmt, "Created") {
				index = "idx_crm_leads_tenant_customers_created" // the customers' view's partial index, smaller than the stage's: the planner reads it
			}
			filters = append(filters, struct {
				name  string
				over  map[string]any
				index string
			}{"stage " + s.String(), map[string]any{"stages": []string{s.String()}}, index})
		}
		for _, fc := range filters {
			over := g.cursor(g.desc)
			maps.Copy(over, fc.over)
			rows = append(rows, pgtest.SortGateRow{
				Name:        fc.name + " " + g.stmt,
				Statement:   pgtest.ShippedStatement(t, "sql/crm_lead_lists.sql", "ListCrmLeadsBy"+g.stmt),
				Named:       leadListNamed(tenantID, over),
				Tenant:      tenantID.String(),
				Modes:       []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: []string{fc.index},
				MinRows:     1, // a range that holds no row proves nothing about its plan
			})
		}
	}
	// A name search under any other sort reads its matches through the name index in no order, at most crmlead.MaxNameSearch+1 of them
	// (the adapter orders them by the sort and refuses a search that fills the read; TestLeadList_NameSearch*): the shipped read is
	// ListCrmLeadsByNamePrefix, a walk of the name index (the owner's own, for a member or the pool) under its LIMIT with no Sort. The
	// statements of the other sorts carry no name arm at all (TestLeadSorts_OnlyTheNameSortsCarryTheNameArm).
	for _, c := range []struct {
		name, prefix, index string
		minRows             int
		owner               map[string]any
	}{
		{"name prefix", "lead 00", "idx_crm_leads_tenant_name_key_id", 1, nil},
		{"name prefix that matches nothing", "zzz", "idx_crm_leads_tenant_name_key_id", 0, nil},
		{"name prefix of a member", "lead 0", "idx_crm_leads_tenant_assignee_name_key_id", 1, map[string]any{"owner_restricted": true, "owner_member": uuid.MustParse(members[0])}},
		{"name prefix of the pool", "lead 0", "idx_crm_leads_pool_name_key_id", 1, map[string]any{"owner_restricted": true, "owner_pool": true}},
	} {
		over := map[string]any{"name_prefix": c.prefix, "page_size": crmlead.MaxNameSearch + 1}
		maps.Copy(over, c.owner)
		rows = append(rows, pgtest.SortGateRow{
			Name:        "filter " + c.name,
			Statement:   pgtest.ShippedStatement(t, "sql/crm_lead_lists.sql", "ListCrmLeadsByNamePrefix"),
			Named:       leadListNamed(tenantID, over),
			Tenant:      tenantID.String(),
			Modes:       []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{c.index},
			MinRows:     c.minRows,
		})
	}
	pgtest.SortGate(t, sharedPG.Pool(), rows)
	for _, mr := range nullable {
		t.Run(mr.row.Name, func(t *testing.T) {
			t.Parallel()
			requireMemberRangeOnly(t, mr)
		})
	}
}

type memberRead struct {
	column string // the member column the index starts after the company with
	row    pgtest.SortGateRow
	member string
}

// requireMemberRangeOnly is the gate of one member's read of a partial index: its index and nothing else, no
// Seq Scan, at most one Sort, and every scan of that index bounded by the company and the member
// (`tenant_id = … AND assignee_membership_id = …` in its index condition), so whatever the planner sorts is
// that member's rows of the index, never the company's.
func requireMemberRangeOnly(t *testing.T, mr memberRead) {
	t.Helper()
	ctx := t.Context()
	args := mr.row.Statement.Args(t, nil, mr.row.Named)
	tx, err := sharedPG.Pool().Begin(ctx)
	require.NoError(t, err)
	rlstest.SetSessionTenant(t, ctx, tx, mr.row.Tenant)
	plan, err := mr.row.Statement.Plan(ctx, tx, args...)
	require.NoError(t, tx.Rollback(ctx))
	require.NoError(t, err)
	require.Equal(t, mr.row.WantIndexes, pgtest.IndexNames(plan), "plan:\n%s", plan)
	sorts := 0
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		switch n.NodeType {
		case "Seq Scan":
			t.Errorf("plan scans the table:\n%s", plan)
		case "Sort", "Incremental Sort":
			sorts++
		}
		if n.IndexName != "" {
			require.Contains(t, n.IndexCond, "tenant_id = '"+mr.row.Tenant+"'", "plan:\n%s", plan)
			require.Contains(t, n.IndexCond, mr.column+" = '"+mr.member+"'", "the index read is not bounded by the member:\n%s", plan)
		}
	})
	require.LessOrEqual(t, sorts, 1, "plan:\n%s", plan)
}

// Only the name sorts (and the views, each with its own bounded statement) carry the name prefix arm: a statement of any other sort
// that took it would sort every match of a short prefix, which no LIMIT bounds. The adapter reads those matches through the name
// sorts (pageNamed) instead.
func TestLeadSorts_OnlyTheNameSortsCarryTheNameArm(t *testing.T) {
	file, err := os.ReadFile("sql/crm_lead_lists.sql")
	require.NoError(t, err)
	for _, g := range leadSortGates {
		_, rest, found := strings.Cut(string(file), "-- name: ListCrmLeadsBy"+g.stmt+" :many")
		require.True(t, found, g.stmt)
		body, _, _ := strings.Cut(rest, "-- name: ")
		require.Equal(t, strings.HasPrefix(g.stmt, "Name"), strings.Contains(body, "name_prefix"), g.stmt)
	}
}
