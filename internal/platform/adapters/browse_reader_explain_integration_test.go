//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.
// arch-test:raw-sql-justified — seeds 5,000 leads, their contacts and 3,000 purchases in a few statements as the schema
//   owner, copied from one real row each, for realistic statistics; the repositories write one lead at a time.

package adapters_test

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// TestBrowseStatements_WalkTheirSortIndex plans each shipped browse statement beside a realistic table (5,000 leads, a
// third sold out, a tenth unlisted, an eighth exclusive, 3,000 purchases, a fifth of them the browsing company's own), as the
// reader runs it (custom plans), with no filter and with each of the 20 filters alone (browseGateFilters): each reads exactly its own partial index, the purchases by
// lead (the anti-join that leaves out what the company holds) and by company (the row-level policy lets a company see what
// it bought), with no Seq Scan and no Sort. It is the gate that lets migration 20261222010005 drop the six indexes no
// browse statement reads.
func TestBrowseStatements_WalkTheirSortIndex(t *testing.T) {
	// arch-test:no-parallel — plans on one owner connection and ANALYZEs the tables
	tenantSeed := seedBrowseGate(t)

	conn, err := platformPool(t).Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()

	type sortCase struct {
		stmt, index string
		cursor      map[string]any
	}
	first := pagination.FirstPageTime(true)
	sorts := []sortCase{
		{"BrowseNewest", "idx_pl_open_verified", map[string]any{"cursor_time": first, "cursor_id": uuid.Max.String()}},
		{"BrowsePriceAsc", "idx_pl_open_price", map[string]any{"cursor_num": int64(math.MinInt64), "cursor_id": pagination.FirstPageIDAsc}},
		{"BrowsePriceDesc", "idx_pl_open_price", map[string]any{"cursor_num": int64(math.MaxInt64), "cursor_id": uuid.Max.String()}},
		{"BrowseSlots", "idx_pl_open_slots", map[string]any{"cursor_num": int32(math.MaxInt32), "cursor_time": first, "cursor_id": uuid.Max.String()}},
		{"BrowseOrderValue", "idx_pl_open_order_value", map[string]any{"cursor_rank": int16(math.MaxInt16), "cursor_time": first, "cursor_id": uuid.Max.String()}},
	}
	filters := browseGateFilters()
	var rows []pgtest.SortGateRow
	for _, s := range sorts {
		for _, flt := range filters {
			named := map[string]any{"tenant": tenantSeed.String(), "page_size": int32(51)}
			for k, v := range s.cursor {
				named[k] = v
			}
			for k, v := range flt.with {
				named[k] = v
			}
			row := pgtest.SortGateRow{
				Name: s.stmt + "/" + flt.name, Statement: pgtest.ShippedStatement(t, "sql/marketplace_browse.sql", s.stmt),
				Named: named, Tenant: tenantSeed.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: []string{s.index, "idx_lp_lead", "idx_lp_tenant_purchased"},
			}
			if flt.name == "exclusive" {
				// An open exclusive lead has no purchase by anyone (its one slot is its only one), so the statement leaves the anti join out:
				// only the row-level policy reads the company's purchases. The walk is the sort's own partial index over the stored
				// exclusive_open column, in order, with no Sort.
				row.WantIndexes = []string{exclusiveOpenIndex[s.stmt], "idx_lp_tenant_purchased"}
			}
			rows = append(rows, row)
		}
	}
	pgtest.SortGate(t, conn.Conn(), rows)
}

// firstLead is the id of the one lead the fixture seeded.
func (f *browseFixture) firstLead(t *testing.T) platformlead.ID {
	t.Helper()
	rows := f.browse(newTenant(), newestDesc, query.MarketplaceFilter{})
	if len(rows) != 1 {
		t.Fatalf("seeded %d leads", len(rows))
	}
	return platformlead.ID(rows[0].ID)
}

// browseGateFilters is every filter the browse offers, alone, with a value the seed reaches (an eighth of the leads are
// exclusive, a sixth are in each state, and so on), beside the unfiltered page. A filter the seed cannot reach would plan
// as a different table than the one a company browses.
func browseGateFilters() []struct {
	name string
	with map[string]any
} {
	one := func(k string, v any) map[string]any { return map[string]any{k: v} }
	return []struct {
		name string
		with map[string]any
	}{
		{"unfiltered", nil},
		{"states", one("states", []string{"Maharashtra"})},
		{"districts", one("districts", []string{"Pune"})},
		{"cities", one("cities", []string{"Pune"})},
		{"pincode_prefixes", one("pincode_prefixes", []string{"411"})},
		{"business_types", one("business_types", []string{"ThirdParty"})},
		{"medicine_systems", one("medicine_systems", []string{"Ayurvedic"})},
		{"order_values", one("order_values", []string{"Upto50000"})},
		{"buy_timelines", one("buy_timelines", []string{"WithinWeek"})},
		{"tiers", one("tiers", []string{"premium"})},
		{"product_ranges", one("product_ranges", []string{"Cardiac"})},
		{"dosage_forms", one("dosage_forms", []string{"Syrup"})},
		{"has_drug_licence", one("has_drug_licence", true)},
		{"has_gst", one("has_gst", true)},
		{"gst_verified", one("gst_verified", true)},
		{"exclusive", one("exclusive", true)},
		{"price_min", one("price_min", int64(90000))},
		{"price_max", one("price_max", int64(30000))},
		{"verified_since", one("verified_since", time.Date(2026, 5, 22, 0, 0, 0, 0, time.UTC))},
		{"slots_min", one("slots_min", int32(2))},
		{"search one token", one("q_tokens", []string{"pun"})},
		{"search two tokens", one("q_tokens", []string{"pune", "cardiac"})},
	}
}

// seedBrowseGate seeds the table the browse plan gates read (5,000 leads, a third sold out, a tenth unlisted, an eighth
// exclusive, 3,000 purchases, a fifth of them the browsing company's own) and answers the browsing company.
func seedBrowseGate(t *testing.T) platformlead.TenantID {
	t.Helper()
	f := newBrowseFixture(t)
	f.seed(seedSpec{})
	tenantSeed := newTenant()
	f.buy(f.firstLead(t), tenantSeed) // a real purchase row to copy
	sharedPG.GiveBack(t,
		pgtest.Rows{Table: "platform.lead_purchases", Where: "true"},
		pgtest.Rows{Table: "platform.platform_leads", Where: "true"},
		pgtest.Rows{Table: "platform.unverified_contacts", Where: "true"})
	owner := ownerConn(t)
	execAll(t, owner, tenantSeed.String(), bulkLeadStatements(5000)...)
	// purchases: a fifth of the leads by the browsing company, the rest by others
	execAll(t, owner, tenantSeed.String(), `INSERT INTO platform.lead_purchases
		   SELECT (jsonb_populate_record(NULL::platform.lead_purchases, to_jsonb(t) || jsonb_build_object(
		     'id', md5('p-' || g)::uuid, 'lead_id', md5('l-' || g)::uuid,
		     'tenant_id', CASE WHEN g % 5 = 0 THEN $1::uuid ELSE md5('other-' || g % 7)::uuid END))).*
		   FROM platform.lead_purchases t, generate_series(1, 3000) g
		   WHERE t.id = (SELECT id FROM platform.lead_purchases LIMIT 1)`)
	sharedPG.Analyze(t, "platform.unverified_contacts", "platform.platform_leads", "platform.lead_purchases")
	return tenantSeed
}

// browseTiers are the sizes of the open exclusive tier the mid-cursor gate plans over: a plan that is right at one size and a Sort
// at another is no gate. tiny and large are made from the gate's own seed (about 375 open exclusive leads) in this order.
var browseTiers = []struct {
	name   string
	adjust []string // run as the owner, then ANALYZE
}{
	{"seed", nil},
	// about 1,100: leads nobody bought (the seed buys the first 3,000) become exclusive
	{"large", []string{`UPDATE platform.platform_leads SET sale_limit = 1, purchase_count = 0
		WHERE id IN (SELECT id FROM platform.platform_leads WHERE listing_state = 'listed' AND sale_limit > 1 AND id NOT IN (SELECT lead_id FROM platform.lead_purchases)
		             ORDER BY id LIMIT 740)`}},
	// 5: every other open exclusive lead is unlisted
	{"tiny", []string{`UPDATE platform.platform_leads SET listing_state = 'unlisted'
		WHERE sale_limit = 1 AND listing_state = 'listed' AND id NOT IN (SELECT id FROM platform.platform_leads WHERE sale_limit = 1 AND listing_state = 'listed' AND purchase_count = 0 ORDER BY id LIMIT 5)`}},
}

// TestBrowseStatements_SeekAtAMidListCursor plans every browse sort, with no `exclusive` filter and with it on and off, at cursors
// taken from inside the set (about 10, 50 and 90 % through it: real rows, not the first page's open bound), over three sizes of the
// exclusive tier, and requires of each plan, on the scan node of the sort's index itself: the keyset in its Index Cond; and of the
// plan: exactly the wanted indexes, no Seq Scan, no Sort. Under the row-level policy a user qual is an index condition only if it is
// leakproof, so a keyset over an expression ran as a Filter and each page re-read the pages before it; and a plan that is an ordered
// walk at the first page can be a Sort of every remaining row at the next, or at another table size, which no first-page gate sees.
func TestBrowseStatements_SeekAtAMidListCursor(t *testing.T) {
	// arch-test:no-parallel — plans on one owner connection and ANALYZEs the tables
	tenantSeed := seedBrowseGate(t)
	owner := ownerConn(t)
	conn, err := platformPool(t).Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()

	type sortCase struct {
		stmt, index, exclusiveIndex string
		keys                        []string // the cursor columns, in the order of the statement's arguments
		names                       []string // the named arguments they fill
		order, keyset               string
	}
	sorts := []sortCase{
		{"BrowseNewest", "idx_pl_open_verified", "idx_pl_xopen_verified", []string{"last_verified_at"}, []string{"cursor_time"}, "last_verified_at DESC, id DESC", "ROW(last_verified_at, id) <"},
		{"BrowsePriceAsc", "idx_pl_open_price", "idx_pl_xopen_price", []string{"current_price_paisa"}, []string{"cursor_num"}, "current_price_paisa ASC, id ASC", "ROW(current_price_paisa, id) >"},
		{"BrowsePriceDesc", "idx_pl_open_price", "idx_pl_xopen_price", []string{"current_price_paisa"}, []string{"cursor_num"}, "current_price_paisa DESC, id DESC", "ROW(current_price_paisa, id) <"},
		{"BrowseSlots", "idx_pl_open_slots", "idx_pl_xopen_verified", []string{"slots_left", "last_verified_at"}, []string{"cursor_num", "cursor_time"}, "slots_left DESC, last_verified_at DESC, id DESC", "ROW(slots_left, last_verified_at, id) <"},
		{"BrowseOrderValue", "idx_pl_open_order_value", "idx_pl_xopen_order_value", []string{"order_value_rank", "last_verified_at"}, []string{"cursor_rank", "cursor_time"}, "order_value_rank DESC, last_verified_at DESC, id DESC", "ROW(order_value_rank, last_verified_at, id) <"},
	}
	for _, tier := range browseTiers {
		// arch-test:serial — the tiers change one table in turn
		t.Run(tier.name, func(t *testing.T) {
			if len(tier.adjust) > 0 {
				execAll(t, owner, "", tier.adjust...)
				sharedPG.Analyze(t, "platform.platform_leads")
			}
			var open int
			if err := owner.QueryRow(t.Context(), `SELECT count(*) FROM platform.platform_leads WHERE listing_state = 'listed' AND sale_limit = 1 AND purchase_count = 0`).Scan(&open); err != nil {
				t.Fatalf("count the open exclusive leads: %v", err)
			}
			t.Logf("tier %s: %d open exclusive leads", tier.name, open)
			type nodeCheck struct {
				name          string
				statement     pgtest.Statement
				named         map[string]any
				index, keyset string
				wants         [][]string
				remaining     int // the rows after the cursor in this seed, counted from the table
			}
			var checks []nodeCheck
			for _, s := range sorts {
				for _, ex := range []string{"any", "exclusive", "shared"} {
					where := "listing_state = 'listed' AND purchase_count < sale_limit"
					base := map[string]any{"tenant": tenantSeed.String(), "page_size": int32(51)}
					index, keyset := s.index, s.keyset
					keys, names, order := s.keys, s.names, s.order
					// the purchases are read by the lead (the anti join that leaves out what the company holds) and by company (the row-level
					// policy lets a company see what it bought); the anti join probes by either unique key
					wants := [][]string{{s.index, "idx_lp_lead", "idx_lp_tenant_purchased"}, {s.index, "idx_lp_lead", "uq_lp_lead_tenant_live"}}
					switch ex {
					case "exclusive":
						where += " AND sale_limit = 1"
						base["exclusive"] = true
						index = s.exclusiveIndex
						if s.stmt == "BrowseSlots" {
							// every open exclusive lead holds one slot: the slots term is the constant 1 and the order is the verified order
							keys, names, order, keyset = []string{"last_verified_at"}, []string{"cursor_time"}, "last_verified_at DESC, id DESC", "ROW(last_verified_at, id) <"
							base["cursor_num"] = int32(1)
						}
						// an open exclusive lead has no purchase by anyone (its slot is its only one), so the statement leaves the anti join out:
						// only the policy reads the company's purchases
						wants = [][]string{{index, "idx_lp_tenant_purchased"}, {index, "idx_lp_lead"}}
					case "shared":
						where += " AND sale_limit > 1"
						base["exclusive"] = false
					}
					cols := strings.Join(keys, ", ") + ", "
					for _, pct := range []int{10, 50, 90} {
						sel := "SELECT " + cols + "id::text AS cid FROM (SELECT id, listing_state, purchase_count, sale_limit, current_price_paisa, last_verified_at, order_value_rank, sale_limit - purchase_count AS slots_left FROM platform.platform_leads) pl WHERE " + where +
							" ORDER BY " + order + " OFFSET (SELECT count(*) * " + strconv.Itoa(pct) + " / 100 FROM platform.platform_leads WHERE " + where + ") LIMIT 1"
						dest := make([]any, len(keys)+1)
						vals := make([]any, len(keys)+1)
						for i := range dest {
							dest[i] = &vals[i]
						}
						if err := owner.QueryRow(t.Context(), sel).Scan(dest...); err != nil {
							t.Fatalf("pick a cursor at %d%%: %v\n%s", pct, err, sel)
						}
						named := map[string]any{}
						for k, v := range base {
							named[k] = v
						}
						for i, n := range names {
							named[n] = vals[i]
						}
						named["cursor_id"] = vals[len(keys)]
						var total int
						if err := owner.QueryRow(t.Context(), "SELECT count(*) FROM platform.platform_leads WHERE "+where).Scan(&total); err != nil {
							t.Fatalf("count the set: %v", err)
						}
						checks = append(checks, nodeCheck{fmt.Sprintf("%s/%s/%s/%d%%", tier.name, s.stmt, ex, pct), pgtest.ShippedStatement(t, "sql/marketplace_browse.sql", s.stmt), named, index, keyset, wants, total - total*pct/100 - 1})
					}
				}
			}
			for _, c := range checks {
				plan := c.statement.PlanBoth(t, conn.Conn(), tenantSeed.String(), c.statement.Args(t, nil, c.named)...)["custom"]
				if problem := midCursorProblem(t, plan, c.index, c.keyset, c.wants, c.remaining, open, 51); problem != "" {
					t.Errorf("%s: %s:\n%s", c.name, problem, plan)
				}
			}
		})
	}
}

// midCursorProblem is what is wrong with a plan of a page at a cursor, or "". The scan node of index must have the keyset in its Index
// Cond (a keyset that is not there, or is there only on a non-leading column, is a walk of the whole index that filters); the plan has
// no Seq Scan and reads one of the wanted index sets; and it has no Sort, except that a Sort is accepted when the rows after the cursor
// (counted from the seed) are at most one page: it then sorts no more than the page it answers, under a scan that seeks.
func midCursorProblem(t testing.TB, plan, index, keyset string, wants [][]string, remaining, tier, page int) string {
	t.Helper()
	if problem := midCursorStrict(t, plan, index, keyset, wants, remaining, page); problem == "" || tier > page {
		return problem
	}
	// the whole exclusive tier is at most a page: any scan of its small indexes reads at most a page, seeking or not, and a Sort of it is
	// a Sort of a page
	sorts, seq, other := 0, 0, false
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		switch n.NodeType {
		case "Seq Scan":
			seq++
		case "Sort", "Incremental Sort":
			sorts++
		}
	})
	for _, name := range pgtest.IndexNames(plan) {
		other = other || !(strings.HasPrefix(name, "idx_pl_xopen_") || strings.HasPrefix(name, "idx_lp_") || name == "uq_lp_lead_tenant_live")
	}
	if seq == 0 && !other && remaining <= page && sorts <= 1 {
		return ""
	}
	return midCursorStrict(t, plan, index, keyset, wants, remaining, page)
}

// midCursorStrict is the rule for a tier larger than a page.
func midCursorStrict(t testing.TB, plan, index, keyset string, wants [][]string, remaining, page int) string {
	t.Helper()
	found, seq, sorts := false, 0, 0
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		found = found || (n.IndexName == index && strings.Contains(n.IndexCond, keyset))
		switch n.NodeType {
		case "Seq Scan":
			seq++
		case "Sort", "Incremental Sort":
			sorts++
		}
	})
	switch {
	case !found:
		return fmt.Sprintf("the keyset %q is not in the Index Cond of the %s scan node (a Filter re-reads every earlier page)", keyset, index)
	case seq > 0:
		return "the plan has a Seq Scan"
	case sorts > 0 && remaining > page:
		return fmt.Sprintf("the plan has %d Sort node(s) over %d rows after the cursor, more than a page of %d", sorts, remaining, page)
	case !slices.ContainsFunc(wants, func(w []string) bool { return slices.Equal(pgtest.IndexNames(plan), slices.Sorted(slices.Values(w))) }):
		return fmt.Sprintf("the plan reads %v, want one of %v", pgtest.IndexNames(plan), wants)
	}
	return ""
}

// exclusiveOpenIndex is, per browse sort, the partial index over exclusive_open that the exclusive arm walks.
var exclusiveOpenIndex = map[string]string{
	"BrowseNewest": "idx_pl_xopen_verified", "BrowsePriceAsc": "idx_pl_xopen_price", "BrowsePriceDesc": "idx_pl_xopen_price",
	"BrowseSlots": "idx_pl_xopen_verified", "BrowseOrderValue": "idx_pl_xopen_order_value",
}

// The mid-cursor rule refuses what it exists to refuse, and accepts the one Sort it allows.
// arch-test:parallel-safe — a pure function over literal plan strings: no database, no process-global state, no side effects.
func TestMidCursorProblem_RefusesAMultiPageSortAndAScanThatDoesNotSeek(t *testing.T) {
	t.Parallel()
	scan := func(index, cond string) string {
		return `{"Node Type": "Index Scan", "Index Name": "` + index + `", "Index Cond": "` + cond + `"}`
	}
	sorted := func(child string) string {
		return `[{"Plan": {"Node Type": "Limit", "Plans": [{"Node Type": "Sort", "Plans": [` + child + `]}]}}]`
	}
	walk := func(child string) string { return `[{"Plan": {"Node Type": "Limit", "Plans": [` + child + `]}}]` }
	const keyset = "ROW(last_verified_at, id) <"
	seeks := scan("idx_pl_xopen_verified", "(ROW(last_verified_at, id) < ROW(1, 2))")
	wants := [][]string{{"idx_pl_xopen_verified"}}
	for name, c := range map[string]struct {
		plan      string
		remaining int
		wantFail  bool
		tier      int // the open exclusive leads; 0 is the seed's 375
	}{
		"an ordered walk":                                                    {walk(seeks), 5000, false, 0},
		"a Sort of at most a page, seeking":                                  {sorted(seeks), 37, false, 0},
		"a Sort of a multi-page remainder":                                   {sorted(seeks), 52, true, 0},
		"a Sort of a page under a scan that filters on a non-leading column": {sorted(scan("idx_pl_xopen_verified", "(id < 'x')")), 10, true, 0},
		"a Sort of a page under another index":                               {sorted(scan("idx_pl_xopen_price", "(ROW(last_verified_at, id) < ROW(1, 2))")), 10, true, 0},
		"a Seq Scan":                                                         {sorted(`{"Node Type": "Seq Scan"}, ` + seeks), 10, true, 0},
		"a Sort of a page under a scan that filters, in a tier of a page":    {sorted(scan("idx_pl_xopen_verified", "(id < 'x')")), 4, false, 5},
		"a multi-page Sort in a tier of a page":                              {sorted(scan("idx_pl_xopen_verified", "(id < 'x')")), 60, true, 5},
	} {
		tier := c.tier
		if tier == 0 {
			tier = 375
		}
		got := midCursorProblem(t, c.plan, "idx_pl_xopen_verified", keyset, wants, c.remaining, tier, 51)
		if (got != "") != c.wantFail {
			t.Errorf("%s: problem %q, want failure %v", name, got, c.wantFail)
		}
	}
}
