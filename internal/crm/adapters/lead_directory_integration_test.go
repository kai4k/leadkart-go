//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 300,000 leads (6 companies x 50,000, so a scan of a company would be
// expensive enough to rule out) in one statement as the schema owner and reads the plans of the SHIPPED
// statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LB-7 and LB-10 on a real database: one read names a page of leads, a name search finds leads by a
// starts-with, case-insensitive match (wildcard characters are literal), and neither crosses a company.
func TestLeadDirectory_ContactsAndSearch(t *testing.T) {
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCrmLeadRepository(pool, tx)
	dir := adapters.NewLeadDirectory(pool, tx)
	tid, other := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	actor := uuid.NewString()

	rep, peer := uuid.NewString(), uuid.NewString()
	add := func(tid tenant.ID, name, phone, assignee string) crmlead.ID {
		l, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: name, PhoneE164: phone, City: "Indore", Pincode: "452001"}, actor, now)
		require.NoError(t, err)
		if assignee != "" {
			require.NoError(t, l.Assign(assignee, actor, "", now))
		}
		require.NoError(t, repo.Add(withTenantCtxFromString(ctx, tid.String()), l))
		return l.ID()
	}
	gupta := add(tid, "Gupta Medical Store", "+919800000001", rep)
	sai := add(tid, "Sai Chemist", "+919800000002", "")
	pct := add(tid, "50% Off Pharma", "+919800000003", "")
	guptaPeer := add(tid, "Gupta Pharma", "+919800000005", peer)
	foreign := add(other, "Gupta Elsewhere", "+919800000004", rep)
	tctx := tenancy.WithID(ctx, tenancy.ID(tid.String()))

	got, err := dir.Contacts(tctx, tenancy.ID(tid), []string{gupta.String(), sai.String(), foreign.String(), uuid.NewString()})
	require.NoError(t, err)
	require.Len(t, got, 2, "the foreign company's lead and the unknown id are absent")
	require.Equal(t, "Gupta Medical Store", got[gupta.String()].Name)
	require.Equal(t, "+919800000002", got[sai.String()].PhoneE164)
	require.Equal(t, "Indore", got[gupta.String()].City, "the one batched lead read names the place too (the Home rows, RG2-M8)")

	found := func(q string) []string {
		out, err := dir.SearchByName(tctx, tenancy.ID(tid), q, 10)
		require.NoError(t, err)
		return out
	}
	require.ElementsMatch(t, []string{gupta.String(), guptaPeer.String()}, found("GUP"), "starts-with, case-insensitive, own company only")
	require.ElementsMatch(t, []string{gupta.String()}, found("gupta med"), "the whole name so far, spaces included")
	scoped := func(q string, assignees ...string) []string {
		out, err := dir.SearchByNameAssignedTo(tctx, tenancy.ID(tid), q, assignees, 10)
		require.NoError(t, err)
		return out
	}
	require.ElementsMatch(t, []string{gupta.String()}, scoped("gup", rep), "inside the rep's scope: the peer's Gupta and the other company's are not matched")
	require.ElementsMatch(t, []string{gupta.String(), guptaPeer.String()}, scoped("gup", rep, peer), "a team scope holds both")
	require.Empty(t, scoped("sai", rep, peer), "an unassigned lead is in no member's scope")
	require.Empty(t, scoped("gup"), "no member: nothing")
	require.Empty(t, found("medical"), "a prefix of the name, not a word inside it")
	require.ElementsMatch(t, []string{pct.String()}, found("50%"), "a % typed by a person is a character, not a wildcard")
	require.Empty(t, found("5_"), "and so is _")
	require.Len(t, found("s"), 1, "Sai Chemist only (Store is the second word of Gupta's name)")
	two, err := dir.SearchByName(tctx, tenancy.ID(tid), "", 1)
	require.NoError(t, err)
	require.Empty(t, two, "an empty query matches nothing (the port refuses it before)")
}

// RG2-M4: the name key and the search bounds are lower-cased by the same function (Postgres lower(), in
// the statement), the stored key ignores the spaces around a name, and a typed name that ends in the
// last character before the surrogates (U+D7FF) does not widen into a range of unrelated names.
func TestLeadDirectory_SearchKeyAndBoundsAgree(t *testing.T) {
	pool := crmRepoFixture(t)
	ctx := t.Context()
	dir := adapters.NewLeadDirectory(pool, pg.NewTransactor(pool))
	tid := ids.NewV7().String()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	add := func(name string) string {
		id := ids.NewV7().String()
		_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at)
			VALUES ($1, $2, 'new', 'warm', $3, '+9198' || lpad((floor(random() * 1e8))::bigint::text, 8, '0'), now())`, id, tid, name)
		require.NoError(t, err)
		return id
	}
	padded := add("  Mahesh Agarwal ")
	edge := add("Ram퟿")
	add("Ram Traders") // sorts after U+D7FF + anything, before U+FFFD: never in "ram퟿..."
	tctx := tenancy.WithID(ctx, tenancy.ID(tid))
	found := func(q string) []string {
		out, err := dir.SearchByName(tctx, tenancy.ID(tid), q, 10)
		require.NoError(t, err)
		return out
	}
	require.ElementsMatch(t, []string{padded}, found("mah"), "the key is the trimmed name: spaces around it never hide it")
	require.ElementsMatch(t, []string{edge}, found("ram퟿"), "the range is the typed text and what follows it, nothing else")
}

// leadByIDKeys are the two unique keys of crm.crm_leads that start with the lead's id: the primary key
// and (id, tenant_id), which the reminders' composite foreign key needs. They answer `id = x` the same
// way, one row per probe, and the planner takes either from one ANALYZE to the next, so EVERY gate of a
// read of leads by id accepts exactly this pair (never "any index"; review FG-M3).
//
// The rule for a batched read by ids, once: `tenant_id = $1 AND id = ANY($2)` is right when its gate,
// on realistic statistics (the owner's ANALYZE of a company among others, a page's worth of ids), shows a
// probe of the unique key under a custom AND a generic plan; a read whose generic plan walked a company
// index instead is written as a LATERAL probe per id (HomeProductNames, HomeMemberNames,
// HomeOrderCustomers). A small table, where a company-range walk is cheap, is not a realistic gate.
var leadByIDKeys = []string{"crm_leads_pkey", "uq_crm_leads_id_tenant"}

// The batched contact read is a point lookup, and the name search is a range over the (tenant, name key)
// index: both under a custom and a generic plan, never a scan of the leads of a company or of every
// company. A trigram index could not serve this behind row-level security (lower() and LIKE are not
// leakproof: measured on this schema, the plan fell back to a bitmap scan of the whole company).
func TestLeadDirectoryReads_UseTheirIndexesUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// The rows land in the package's shared table, whose statistics every later plan gate reads: they go
	// away with the test, and the statistics are gathered again without them.
	tail := crmTail("dt", 6)
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.crm_leads", Where: `tenant_id IN (SELECT md5('dt' || g)::uuid FROM generate_series(0, 5) g)`}, tail.Rows("crm.crm_leads"))
	// 6 companies x 50,000 leads, each company's leads spread over its 50 members (member k works in
	// company k % 6), so a rep holds about 1,000 leads and a sixteenth of them start with "store a".
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, created_at)
		SELECT gen_random_uuid(), md5('dt' || (g % 6))::uuid, 'new', 'warm', 'Store ' || md5(g::text),
		       '+9197' || lpad(g::text, 8, '0'), md5('dm' || (g % 300))::uuid, now() - (g || ' minutes')::interval
		FROM generate_series(1, 300000) g`)
	require.NoError(t, err)
	// and company 0's unassigned pool: 5,000 leads no member holds, so the pool searches are priced on a real pool
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at)
		SELECT gen_random_uuid(), md5('dt0')::uuid, 'new', 'warm', 'Pool ' || md5(g::text), '+9196' || lpad(g::text, 8, '0'), now() - (g || ' seconds')::interval
		FROM generate_series(1, 5000) g`)
	require.NoError(t, err)
	// beside the long tail of one-lead companies (crmTail), which also gathers the statistics
	pgtest.SeedTail(t, owner, tail, "crm.crm_leads")
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('dt0')::uuid`).Scan(&tenantID))
	// a page's worth of customers (the orders and notes lists name 50 rows with one read)
	var page []string
	rows, err := owner.Query(ctx, `SELECT id::text FROM crm.crm_leads WHERE tenant_id = $1 ORDER BY created_at DESC LIMIT 50`, tenantID)
	require.NoError(t, err)
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		page = append(page, id)
	}
	require.NoError(t, rows.Err())
	var team []string // eight members of company 0
	for k := 0; k < 48; k += 6 {
		var m uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('dm' || $1::text)::uuid`, strconv.Itoa(k)).Scan(&m))
		team = append(team, m.String())
	}

	contacts := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "ListLeadContactsByIDs")
	search := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "SearchLeadIDsByName")
	// the relink's locked reads of a batch of customers (lane ST), one probe of the key per id like the contacts
	pending := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "ListPendingOwnersOfCrmLeads")
	forUpdate := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "ListCrmLeadsForUpdate")
	// the imported-lead steps subscriber's read of the leads of a chunk that still carry a next step: a probe per id
	steps := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "ListImportedLeadsPendingStep")
	// the follow-ups import's owner and creator of the leads of a chunk, and the keys an import already landed
	filers := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "ListCrmLeadFilersByIDs")
	keyed := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "ListCrmLeadIDsBySourceKeys")
	scoped := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "SearchLeadIDsByNameAssignedTo")
	phone := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "SearchLeadIDsByPhone")
	phoneScoped := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "SearchLeadIDsByPhoneAssignedTo")
	gstin := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "SearchLeadIDsByGSTIN")
	gstinScoped := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "SearchLeadIDsByGSTINAssignedTo")
	namePool := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "SearchLeadIDsByNameUnassigned")
	phonePool := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "SearchLeadIDsByPhoneUnassigned")
	// who holds leads (the sales targets' people): one probe per member of an index that starts
	// with (tenant, assignee); every such index answers it alike
	owners := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "ListMembersHoldingLeads")
	byAssignee := []string{"idx_crm_leads_tenant_assignee", "idx_crm_leads_tenant_assignee_name_key_id", "idx_crm_leads_tenant_assignee_created",
		"idx_crm_leads_assignee_last_contacted", "idx_crm_leads_assignee_never_contacted", "idx_crm_leads_assignee_next_follow_up",
		"idx_crm_leads_assignee_no_follow_up", "idx_crm_leads_assignee_temperature_rank", "idx_crm_leads_tenant_assignee_phone_key"}
	byName := map[string]any{"name_prefix": "Store A", "row_limit": 2001}
	withMembers := func(members []string) map[string]any {
		named := maps.Clone(byName)
		named["assignees"], named["tenant_id"] = members, tenantID
		return named
	}
	// the contacts read each asked lead by a probe of one of its keys, never the company's leads
	leadKeys := pgtest.UniqueKeysWith(t, sharedPG.Pool(), "crm.crm_leads", "id")
	probes := func(t *testing.T, plan, what string) { t.Helper(); leadKeys.RequireProbes(t, plan, what) }
	// the relink's locked reads also lock each customer where they probe it, in id order (one lock order with
	// every batch writer)
	lockedProbes := func(t *testing.T, plan, what string) {
		t.Helper()
		leadKeys.RequireProbes(t, plan, what)
		pgtest.RequireLocksInKeyOrder(t, plan, what)
	}
	// the scoped search walks each member's own leads in name order from the prefix and stops at the
	// limit: company and member fixed in the index condition, never a sort of what it found
	// a phone search names 4 digits at least, so a member's matches are few: the planner may read them and sort them
	// (sortsItsMatches) rather than walk the index in order; the read stays inside the member's own range either way
	perMemberOn := func(index string, sortsItsMatches bool) func(t *testing.T, plan, what string) {
		return func(t *testing.T, plan, what string) {
			t.Helper()
			walks := 0
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				if !sortsItsMatches {
					require.NotContains(t, n.NodeType, "Sort", "%s sorts what it found, the walk no longer stops at the limit:\n%s", what, plan)
				}
				if n.IndexName == "" { // a Bitmap Heap Scan: its Bitmap Index Scan names the index
					return
				}
				walks++
				require.Equal(t, index, n.IndexName, "%s reads leads by %s %q, not each member's name walk:\n%s", what, n.NodeType, n.IndexName, plan)
				require.Contains(t, n.IndexCond, "tenant_id = ", "%s walks the index without the company fixed:\n%s", what, plan)
				require.Contains(t, n.IndexCond, "assignee_membership_id = ", "%s walks the index without the member fixed:\n%s", what, plan)
			})
			require.Positive(t, walks, "%s reads no lead:\n%s", what, plan)
		}
	}
	perMember := perMemberOn("idx_crm_leads_tenant_assignee_name_key_id", false)
	cases := []struct {
		name  string
		st    pgtest.Statement
		args  []any
		index []string // the only index the plan may read (exactly one of these), under both plans
		also  func(t *testing.T, plan, what string)
	}{
		{"contacts", contacts, contacts.Args(t, nil, map[string]any{"tenant_id": tenantID, "lead_ids": page}), leadByIDKeys, probes},
		{"pending owners, locked", pending, pending.Args(t, nil, map[string]any{"tenant_id": tenantID, "ids": page}), leadByIDKeys, lockedProbes},
		{"leads for update", forUpdate, forUpdate.Args(t, nil, map[string]any{"tenant_id": tenantID, "ids": page}), leadByIDKeys, lockedProbes},
		{"imported lead steps", steps, steps.Args(t, nil, map[string]any{"tenant_id": tenantID, "ids": page}), leadByIDKeys, probes},
		{"lead filers", filers, filers.Args(t, nil, map[string]any{"tenant_id": tenantID, "ids": page}), leadByIDKeys, probes},
		{"keys landed by an import", keyed, keyed.Args(t, nil, map[string]any{"tenant_id": tenantID, "import_kind": "leads", "keys": []string{"k1", "k2", "k3"}}), []string{"uq_crm_leads_source_key"}, nil},
		{"search, all scope", search, search.Args(t, []any{tenantID}, byName), []string{"idx_crm_leads_tenant_name_key_id"}, nil},
		{"search, own scope", scoped, scoped.Args(t, nil, withMembers(team[:1])), []string{"idx_crm_leads_tenant_assignee_name_key_id"}, perMember},
		{"search, team scope", scoped, scoped.Args(t, nil, withMembers(team)), []string{"idx_crm_leads_tenant_assignee_name_key_id"}, perMember},
		{"phone search, exact", phone, phone.Args(t, []any{tenantID}, map[string]any{"digits": "9700001234", "row_limit": 2001}), []string{"idx_crm_leads_tenant_phone_key"}, nil},
		{"phone search, prefix", phone, phone.Args(t, []any{tenantID}, map[string]any{"digits": "97000", "row_limit": 2001}), []string{"idx_crm_leads_tenant_phone_key"}, nil},
		{"phone search, team scope", phoneScoped, phoneScoped.Args(t, nil, map[string]any{"tenant_id": tenantID, "assignees": team, "digits": "97000", "row_limit": 2001}), []string{"idx_crm_leads_tenant_assignee_phone_key"}, perMemberOn("idx_crm_leads_tenant_assignee_phone_key", true)},
		{"gstin search", gstin, gstin.Args(t, nil, map[string]any{"tenant_id": tenantID, "gstin": "23ABCDE1234F1Z5", "row_limit": 501}), []string{"idx_crm_leads_tenant_gstin_key"}, nil},
		{"gstin search, team scope", gstinScoped, gstinScoped.Args(t, nil, map[string]any{"tenant_id": tenantID, "assignees": team, "gstin": "23ABCDE1234F1Z5", "row_limit": 501}), []string{"idx_crm_leads_tenant_gstin_key"}, nil},
		{"search, the pool", namePool, namePool.Args(t, nil, map[string]any{"tenant_id": tenantID, "name_prefix": "Pool A", "row_limit": 2001}), []string{"idx_crm_leads_pool_name_key_id"}, nil},
		{"phone search, the pool", phonePool, phonePool.Args(t, nil, map[string]any{"tenant_id": tenantID, "digits": "96000", "row_limit": 2001}), []string{"idx_crm_leads_pool_phone_key"}, nil},
		{"lead owners of a team", owners, owners.Args(t, nil, map[string]any{"tenant_id": tenantID, "member_ids": team}), byAssignee, nil},
	}
	for _, tc := range cases {
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return tc.st.Plan(ctx, tx, tc.args...) },
			"generic": func(tx pgx.Tx) (string, error) { return tc.st.GenericPlan(ctx, tx, tc.args...) },
		} {
			tx, err := sharedPG.Pool().Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
			got, err := plan(tx)
			require.NoError(t, tx.Rollback(ctx))
			require.NoError(t, err)
			if tc.also != nil {
				tc.also(t, got, tc.name+" "+mode)
			}
			read := pgtest.IndexNames(got)
			require.Len(t, read, 1, "%s %s plan reads %v, want exactly one of %v:\n%s", tc.name, mode, read, tc.index, got)
			require.Contains(t, tc.index, read[0], "%s %s plan reads another index than its own:\n%s", tc.name, mode, got)
			require.NotContains(t, got, "Seq Scan", "%s %s plan scans the whole table:\n%s", tc.name, mode, got)
		}
	}
}

// A phone is found by its whole number or its first digits, however it is typed; a lead of another company or outside the scope never.
func TestLeadDirectory_PhoneSearch(t *testing.T) {
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCrmLeadRepository(pool, tx)
	dir := adapters.NewLeadDirectory(pool, tx)
	tid, other := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	actor, rep := uuid.NewString(), uuid.NewString()
	add := func(tid tenant.ID, name, phone, gstin, assignee string) crmlead.ID {
		l, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: name, PhoneE164: phone, GSTIN: gstin, City: "Indore", Pincode: "452001"}, actor, now)
		require.NoError(t, err)
		if assignee != "" {
			require.NoError(t, l.Assign(assignee, actor, "", now))
		}
		require.NoError(t, repo.Add(withTenantCtxFromString(ctx, tid.String()), l))
		return l.ID()
	}
	mine := add(tid, "Mine", "+919876543210", "23ABCDE1234F1Z5", rep)
	add(tid, "Pool", "+919876500000", "", "")
	add(tid, "Elsewhere", "+919876543211", "23ABCDE1234F1Z5", "")
	foreign := add(other, "Foreign", "+919876543210", "23ABCDE1234F1Z5", "")
	tctx := tenancy.WithID(ctx, tenancy.ID(tid.String()))

	phone := func(q string) []string {
		out, err := dir.SearchByPhone(tctx, tenancy.ID(tid), q, 10)
		require.NoError(t, err)
		return out
	}
	require.Contains(t, phone("+91 98765 43210"), mine.String(), "the whole number as typed")
	require.Contains(t, phone("98765"), mine.String(), "its first digits")
	require.NotContains(t, phone("98765"), foreign.String(), "never another company's lead")
	require.Len(t, phone("98765"), 3, "mine, the pool lead and the same number in the same company")
	require.Empty(t, phone("12345"), "a prefix nobody has")
	require.Empty(t, phone(""), "blank finds nothing")
	_, err := dir.SearchByPhone(tctx, tenancy.ID(tid), "98", 10)
	require.Error(t, err, "under four digits is not a search")
	scoped, err := dir.SearchByPhoneAssignedTo(tctx, tenancy.ID(tid), "98765", []string{rep}, 10)
	require.NoError(t, err)
	require.Equal(t, []string{mine.String()}, scoped, "inside the rep's scope only")

	byGSTIN, err := dir.SearchByGSTIN(tctx, tenancy.ID(tid), "23ABCDE1234F1Z5", 10)
	require.NoError(t, err)
	require.Len(t, byGSTIN, 2, "mine and the other lead of the company, never the other company's")
	require.NotContains(t, byGSTIN, foreign.String())
	byGSTIN, err = dir.SearchByGSTINAssignedTo(tctx, tenancy.ID(tid), "23ABCDE1234F1Z5", []string{rep}, 10)
	require.NoError(t, err)
	require.Equal(t, []string{mine.String()}, byGSTIN, "inside the rep's scope only")
	none, err := dir.SearchByGSTIN(tctx, tenancy.ID(tid), "", 10)
	require.NoError(t, err)
	require.Empty(t, none, "blank finds nothing")

}

// A scoped search finds only the scope's leads (its members' and, when the scope names it, the pool), by name and by
// phone, and its cap counts only those: a company full of the same name never makes a rep's search too broad.
func TestLeadDirectory_ScopedSearchCountsOnlyTheScope(t *testing.T) {
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCrmLeadRepository(pool, tx)
	dir := adapters.NewLeadDirectory(pool, tx)
	tid := tenant.ID(ids.NewV7().String())
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	actor, rep, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	n := 0
	add := func(name, assignee string) crmlead.ID {
		n++
		phone := fmt.Sprintf("+9198765%05d", n)
		l, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: name, PhoneE164: phone, City: "Indore", Pincode: "452001"}, actor, now)
		require.NoError(t, err)
		if assignee != "" {
			require.NoError(t, l.Assign(assignee, actor, "", now))
		}
		require.NoError(t, repo.Add(withTenantCtxFromString(ctx, tid.String()), l))
		return l.ID()
	}
	mine, pooled := add("Sharma Mine", rep), add("Sharma Pool", "")
	for range 6 {
		add("Sharma Theirs", other)
	}
	tctx := tenancy.WithID(ctx, tenancy.ID(tid.String()))
	find := func(by func(context.Context, tenancy.ID, string, []string, int) ([]string, error), text string, scope []string, limit int) []string {
		out, err := by(tctx, tenancy.ID(tid), text, scope, limit)
		require.NoError(t, err)
		return out
	}
	// digits the port already read (a number typed 00123 is the digits 0123) are never read a second time
	for _, scope := range [][]string{nil, {rep}, {rep, crmlead.UnassignedPool}} {
		_, err := dir.FindByPhone(tctx, tenancy.ID(tid), "0123", scope, 10)
		require.NoError(t, err, "scope %v", scope)
	}
	for name, by := range map[string]struct {
		fn   func(context.Context, tenancy.ID, string, []string, int) ([]string, error)
		text string
	}{"name": {dir.FindByName, "sharma"}, "phone": {dir.FindByPhone, "98765"}} {
		require.Len(t, find(by.fn, by.text, nil, 20), 8, "%s: no scope is the company", name)
		require.Equal(t, []string{mine.String()}, find(by.fn, by.text, []string{rep}, 20), "%s: the rep's own book only", name)
		require.ElementsMatch(t, []string{mine.String(), pooled.String()}, find(by.fn, by.text, []string{rep, crmlead.UnassignedPool}, 20), "%s: and the pool when the scope has it", name)
		require.Empty(t, find(by.fn, by.text, []string{}, 20), "%s: an empty scope finds nothing", name)
		require.Len(t, find(by.fn, by.text, []string{rep, crmlead.UnassignedPool}, 3), 2, "%s: the cap counts only what the scope sees", name)
	}
}
