//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — seeds 60,000 leads in one statement as the schema owner and reads the plans of
// the SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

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
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/leadlistsgen"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// leadWalkGate is one lead-list walk statement: the order it walks (for its first-page bound), the index the company's walk reads and the index each
// axis of the read walks (an assignee's, a city's, a stage's, the pool's where the sort has one).
type leadWalkGate struct {
	stmt              string // the statement's name after WalkCrmLeadsBy
	desc              bool
	company, assignee string
	city, stage       string
	pool              string // "" = the sort has no index of its own for the pool: its walk is the company's, the pool a residual
	cursor            func(desc bool) map[string]any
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

var leadWalkGates = []leadWalkGate{
	{"CreatedDesc", true, "idx_crm_leads_tenant_created", "idx_crm_leads_tenant_assignee_created", "idx_crm_leads_tenant_city_key", "idx_crm_leads_stage_created", "idx_crm_leads_tenant_unassigned_created", timeCursor},
	{"CreatedAsc", false, "idx_crm_leads_tenant_created", "idx_crm_leads_tenant_assignee_created", "idx_crm_leads_tenant_city_key", "idx_crm_leads_stage_created", "idx_crm_leads_tenant_unassigned_created", timeCursor},
	{"LastContactedDesc", true, "idx_crm_leads_tenant_last_contacted", "idx_crm_leads_assignee_last_contacted", "idx_crm_leads_city_last_contacted", "idx_crm_leads_stage_last_contacted", "", timeCursor},
	{"LastContactedAsc", false, "idx_crm_leads_tenant_last_contacted", "idx_crm_leads_assignee_last_contacted", "idx_crm_leads_city_last_contacted", "idx_crm_leads_stage_last_contacted", "", timeCursor},
	{"LastContactedNullsDesc", true, "idx_crm_leads_tenant_never_contacted", "idx_crm_leads_assignee_never_contacted", "idx_crm_leads_city_never_contacted", "idx_crm_leads_stage_never_contacted", "", idCursor},
	{"LastContactedNullsAsc", false, "idx_crm_leads_tenant_never_contacted", "idx_crm_leads_assignee_never_contacted", "idx_crm_leads_city_never_contacted", "idx_crm_leads_stage_never_contacted", "", idCursor},
	{"NextFollowUpAsc", false, "idx_crm_leads_tenant_next_follow_up", "idx_crm_leads_assignee_next_follow_up", "idx_crm_leads_city_next_follow_up", "idx_crm_leads_stage_next_follow_up", "", timeCursor},
	{"NextFollowUpNullsAsc", false, "idx_crm_leads_tenant_no_follow_up", "idx_crm_leads_assignee_no_follow_up", "idx_crm_leads_city_no_follow_up", "idx_crm_leads_stage_no_follow_up", "", idCursor},
	{"NameAsc", false, "idx_crm_leads_tenant_name_key_id", "idx_crm_leads_tenant_assignee_name_key_id", "idx_crm_leads_city_name_key", "idx_crm_leads_stage_name_key", "idx_crm_leads_pool_name_key_id", textCursor},
	{"NameDesc", true, "idx_crm_leads_tenant_name_key_id", "idx_crm_leads_tenant_assignee_name_key_id", "idx_crm_leads_city_name_key", "idx_crm_leads_stage_name_key", "idx_crm_leads_pool_name_key_id", textCursor},
	{"TemperatureDesc", true, "idx_crm_leads_tenant_temperature_rank", "idx_crm_leads_assignee_temperature_rank", "idx_crm_leads_city_temperature_rank", "idx_crm_leads_stage_temperature_rank", "", numCursor},
}

// keysetOf is the text a plan's Index Cond must carry for the walk's keyset (a keyset the planner turned into a Filter reads the index from its start and
// drops rows): the walk's keys and id as the server prints a row comparison, in the statement's direction.
func keysetOf(t testing.TB, stmt string, desc bool) string {
	t.Helper()
	st, ok := leadlistsgen.Statement(leadlistsgen.StatementPrefix + stmt)
	require.True(t, ok, stmt)
	op := ">"
	if desc {
		op = "<"
	}
	cols := st.CursorParams()
	if len(cols) == 1 {
		return "id " + op // the id alone
	}
	names := make([]string, 0, len(cols))
	if len(st.Keys) > 0 {
		for _, k := range st.Keys {
			names = append(names, k.Name)
		}
	} else {
		names = append(names, st.Key)
	}
	return "ROW(" + strings.Join(append(names, "id"), ", ") + ") " + op
}

// leadWalkRow is one row of the gate: the walk statement on the axis named by over (the selector and what it pins), reading index, as the shipped text
// plans under the custom plans the reader runs, with the walk's own bounds held: at most the scan budget read (and exactly the steps it counts); a walk
// that judges nothing the index does not serve reads at most its page (PageReads); the keyset in the index's own condition. A row that is meant to spend
// its budget on a filter that matches nothing states the entries it must read at least (mustRead: the whole budget over the company, a few hundred over one
// member's range, which holds fewer), any other must find a match (MinMatched): a walk that reads nothing proves nothing about its plan.
func leadWalkRow(t *testing.T, name string, g leadWalkGate, tenantID uuid.UUID, index string, over map[string]any, mustRead int) pgtest.SortGateRow {
	t.Helper()
	named := leadListNamed(tenantID, g.cursor(g.desc))
	maps.Copy(named, over)
	keyset := keysetOf(t, g.stmt, g.desc)
	row := pgtest.SortGateRow{
		Name: g.stmt + " " + name, Statement: pgtest.ShippedStatement(t, "sql/crm_lead_lists.sql", leadlistsgen.StatementPrefix+g.stmt), Named: named, Tenant: tenantID.String(),
		Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{index}, ScanBudget: pagination.ScanBudget, StepsColumn: "scanned",
		PlanChecks: []func(testing.TB, pgtest.PlanMode, string){func(t testing.TB, _ pgtest.PlanMode, plan string) {
			t.Helper()
			found := false
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				found = found || (n.IndexName == index && strings.Contains(n.IndexCond, keyset))
			})
			if !found {
				t.Errorf("%q is in no Index Cond of %s (it would be read as a Filter):\n%s", keyset, index, plan)
			}
		}},
	}
	if named["has_residual"] == false {
		row.PageReads = named["page_size"].(int)
	}
	if mustRead > 0 {
		row.ScanAtLeast = mustRead
	} else {
		row.MinMatched = 1
	}
	return row
}

// Every lead-list walk is served by the index of its sort, in order, with no Sort node, for the company, each assignee, each city, each stage and (where
// the sort has an index for it) the pool, under the custom plans the reader runs (JoinTxPgxTenantSnapshot): a recursive LIMIT 1 seek per index entry, the
// keyset in the index condition, every filter the index does not serve a residual of the row the seek returns, at most scan_budget + 1 entries read and a
// walk that judges nothing reads its page and no more. This is the gate the sort statements' plan rows were, converted to walks (LF-SB-3).
func TestLeadWalks_ReadTheirIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner := crmSeedOwner(t, "ls")
	// 6 companies x 10,000 leads, each member holding about 1,000 of them, each of the 6 stages and 8 cities about 1 in 6 and 1 in 8 of every company (stage and
	// city follow g / 6, not the company g % 6, so every company holds every one), 1 in 5 has no assignee, 3 in 10 were never called, 3 in 5 have no follow-up (the last two by g / 7 and g / 5, not g itself, so that
	// each member, whose g is fixed modulo 60, holds both the leads that have a value and the ones that do not: a segment that reads nothing proves nothing)
	_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id,
			created_at, last_contacted_at, next_follow_up_at, city)
		SELECT gen_random_uuid(), md5('ls' || (g % 6))::uuid, (ARRAY['new','contacted','interested','negotiation','converted','lost'])[1 + (g / 6) % 6], (ARRAY['hot','warm','cold','dead'])[1 + g % 4],
		       'Lead ' || md5(g::text), '+9198' || lpad(g::text, 8, '0'),
		       CASE WHEN g % 5 = 0 THEN NULL ELSE md5('la' || (g % 60))::uuid END,
		       now() - (g || ' minutes')::interval,
		       CASE WHEN (g / 7) % 10 < 7 THEN now() - ((g * 7) % 100000 || ' minutes')::interval END,
		       CASE WHEN (g / 5) % 5 < 2 THEN now() + ((g * 13) % 50000 || ' minutes')::interval END,
		       'City ' || ((g / 6) % 8)
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, crmTail("ls", 6), "crm.crm_leads")
	_, err = owner.Exec(ctx, `ANALYZE crm.crm_leads`)
	require.NoError(t, err)
	pgtest.Seeded(t, owner, "crm.crm_leads")
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ls0')::uuid`).Scan(&tenantID))
	var members []uuid.UUID
	for _, i := range []string{"6", "12", "18"} { // three members of company 0
		var m uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('la' || $1::text)::uuid`, i).Scan(&m))
		members = append(members, m)
	}

	var rows []pgtest.SortGateRow
	for _, g := range leadWalkGates {
		rows = append(rows, leadWalkRow(t, "company", g, tenantID, g.company, nil, 0))
		for i, m := range members {
			rows = append(rows, leadWalkRow(t, "member "+string(rune('0'+i)), g, tenantID, g.assignee,
				map[string]any{"walk": "assignee", "walk_member": m, "owner_restricted": true, "owner_members": []uuid.UUID{m}}, 0))
		}
		rows = append(rows, leadWalkRow(t, "city", g, tenantID, g.city, map[string]any{"walk": "city", "walk_city": "city 7", "cities": []string{"city 7"}}, 0))
		for _, s := range []crmlead.Stage{crmlead.StageNew, crmlead.StageContacted, crmlead.StageInterested, crmlead.StageNegotiation, crmlead.StageConverted, crmlead.StageLost} {
			index := g.stage
			if s == crmlead.StageLost && strings.HasPrefix(g.stmt, "Created") {
				index = "idx_crm_leads_lost_created" // the lost view's partial index, smaller than the stage's: the planner reads it
			}
			if s == crmlead.StageConverted && strings.HasPrefix(g.stmt, "Created") {
				index = "idx_crm_leads_tenant_customers_created" // the customers' view's partial index, smaller than the stage's: the planner reads it
			}
			rows = append(rows, leadWalkRow(t, "stage "+s.String(), g, tenantID, index, map[string]any{"walk": "stage", "walk_stage": s.String(), "stages": []string{s.String()}}, 0))
		}
		if g.pool != "" {
			rows = append(rows, leadWalkRow(t, "pool", g, tenantID, g.pool, map[string]any{"walk": "pool", "owner_restricted": true, "owner_pool": true}, 0))
		}
		// a filter the walk's index does not serve is a residual: the walk spends the whole budget on a filter that matches nothing, and no more
		rows = append(rows, leadWalkRow(t, "company with a residual that matches nothing", g, tenantID, g.company,
			map[string]any{"has_residual": true, "districts": []string{"nowhere"}}, pagination.ScanBudget))
		// the walk reads every entry the member's range of this segment holds, or the budget when that is less: counted from the seed, so a walk that stops
		// short anywhere fails (review M5)
		rows = append(rows, leadWalkRow(t, "member with a residual that matches nothing", g, tenantID, g.assignee,
			map[string]any{"walk": "assignee", "walk_member": members[0], "owner_restricted": true, "owner_members": []uuid.UUID{members[0]}, "has_residual": true, "districts": []string{"nowhere"}},
			min(pagination.ScanBudget, segmentCount(t, owner, tenantID, members[0], g.stmt))))
	}
	// The name sorts serve the name prefix in the seek (an index range), so a search walks the name index in order and stops at its page; under every other
	// sort the prefix is a residual of that sort's own walk, which reads up to the budget to find its page.
	for _, c := range []struct {
		name, prefix, index string
		owner               map[string]any
	}{
		{"name prefix", "lead 00", "idx_crm_leads_tenant_name_key_id", nil},
		{"name prefix of a member", "lead 0", "idx_crm_leads_tenant_assignee_name_key_id", map[string]any{"walk": "assignee", "walk_member": members[0], "owner_restricted": true, "owner_members": []uuid.UUID{members[0]}}},
		{"name prefix of the pool", "lead 0", "idx_crm_leads_pool_name_key_id", map[string]any{"walk": "pool", "owner_restricted": true, "owner_pool": true}},
	} {
		for _, g := range leadWalkGates {
			if !strings.HasPrefix(g.stmt, "Name") {
				continue
			}
			over := map[string]any{"name_prefix": c.prefix}
			maps.Copy(over, c.owner)
			rows = append(rows, leadWalkRow(t, c.name, g, tenantID, c.index, over, 0))
		}
	}
	for _, g := range leadWalkGates {
		if strings.HasPrefix(g.stmt, "Name") {
			rows = append(rows, leadWalkRow(t, "name prefix that matches nothing", g, tenantID, g.company, map[string]any{"name_prefix": "zzz"}, 0))
			rows[len(rows)-1].MinMatched = 0
			continue
		}
		rows = append(rows, leadWalkRow(t, "name prefix as a residual", g, tenantID, g.company, map[string]any{"has_residual": true, "name_prefix": "lead 0"}, 0))
	}
	pgtest.SortGate(t, sharedPG.Pool(t), rows)
}

// rowQuerier is what segmentCount needs of the owner's connection.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// segmentCount is how many leads the member holds in the segment the statement walks: all of them for a sort without nulls, those with a value for a value
// segment, those without for a null segment.
func segmentCount(t *testing.T, owner rowQuerier, tenantID, member uuid.UUID, stmt string) int {
	t.Helper()
	cond := "true"
	switch {
	case strings.HasPrefix(stmt, "LastContactedNulls"):
		cond = "last_contacted_at IS NULL"
	case strings.HasPrefix(stmt, "LastContacted"):
		cond = "last_contacted_at IS NOT NULL"
	case strings.HasPrefix(stmt, "NextFollowUpNulls"):
		cond = "next_follow_up_at IS NULL"
	case strings.HasPrefix(stmt, "NextFollowUp"):
		cond = "next_follow_up_at IS NOT NULL"
	}
	var n int
	require.NoError(t, owner.QueryRow(t.Context(), "SELECT count(*) FROM crm.crm_leads WHERE tenant_id = $1 AND assignee_membership_id = $2 AND "+cond, tenantID, member).Scan(&n))
	require.Positive(t, n, "%s: the member holds none of the segment: the row proves nothing", stmt)
	return n
}
