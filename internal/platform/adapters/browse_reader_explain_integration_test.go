//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.
// arch-test:raw-sql-justified — seeds 5,000 leads, their contacts and 3,000 purchases in a few statements as the schema
//   owner, copied from one real row each, for realistic statistics; the repositories write one lead at a time.

package adapters_test

import (
	"math"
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
		{"BrowseSlots", "idx_pl_open_slots", map[string]any{"cursor_num": int32(math.MaxInt32), "cursor_id": uuid.Max.String()}},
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
			if s.stmt == "BrowseSlots" && flt.name == "exclusive" {
				// Every exclusive lead holds one slot, so the slots order of the exclusive leads is their id order and the partial index
				// holds exactly them in it: the statement walks it (the keyset an Index Cond on the stored slots_left) with no Sort, and the
				// purchases are left out by the same two reads as under every other sort.
				row.WantIndexes = []string{"idx_pl_open_exclusive_slots", "idx_lp_lead", "idx_lp_tenant_purchased"}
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

// TestBrowseStatements_SeekAtAMidListCursor plans every browse sort, with no `exclusive` filter and with it on and off, at a
// cursor taken from the middle of the open leads (a real row, not the first page's open bound) and requires the keyset to be
// in the Index Cond of the sort's index. Under the row-level policy a user qual is an index condition only if it is leakproof,
// so a keyset over an expression (the slots left as `sale_limit - purchase_count`: int4mi is not leakproof) runs as a Filter on
// the walk and each page re-reads every row of the pages before it, which no first-page gate can see.
func TestBrowseStatements_SeekAtAMidListCursor(t *testing.T) {
	// arch-test:no-parallel — plans on one owner connection and ANALYZEs the tables
	tenantSeed := seedBrowseGate(t)
	owner := ownerConn(t)
	conn, err := platformPool(t).Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()

	// each sort: its statement, index, the open leads' sort key columns (one text-castable value each, in order), and the keyset text
	// the Index Cond must carry
	type sortCase struct {
		stmt, index, exclusiveIndex string
		keys                        []string // select list of the cursor columns, in the order of the statement's arguments
		names                       []string // the named arguments they fill
		order, keyset               string
	}
	sorts := []sortCase{
		{"BrowseNewest", "idx_pl_open_verified", "", []string{"last_verified_at"}, []string{"cursor_time"}, "last_verified_at DESC, id DESC", "ROW(last_verified_at, id) <"},
		{"BrowsePriceAsc", "idx_pl_open_price", "", []string{"current_price_paisa"}, []string{"cursor_num"}, "current_price_paisa ASC, id ASC", "ROW(current_price_paisa, id) >"},
		{"BrowsePriceDesc", "idx_pl_open_price", "", []string{"current_price_paisa"}, []string{"cursor_num"}, "current_price_paisa DESC, id DESC", "ROW(current_price_paisa, id) <"},
		{"BrowseSlots", "idx_pl_open_slots", "idx_pl_open_exclusive_slots", []string{"slots_left"}, []string{"cursor_num"}, "slots_left DESC, id DESC", "ROW(slots_left, id) <"},
		{"BrowseOrderValue", "idx_pl_open_order_value", "", []string{"order_value_rank", "last_verified_at"}, []string{"cursor_rank", "cursor_time"}, "order_value_rank DESC, last_verified_at DESC, id DESC", "ROW(order_value_rank, last_verified_at, id) <"},
	}
	for _, s := range sorts {
		for _, ex := range []string{"any", "exclusive", "shared"} {
			// arch-test:serial — the subtests plan on one pooled connection
			t.Run(s.stmt+"/"+ex, func(t *testing.T) {
				where := "listing_state = 'listed' AND purchase_count < sale_limit"
				named := map[string]any{"tenant": tenantSeed.String(), "page_size": int32(51)}
				index := s.index
				switch ex {
				case "exclusive":
					where += " AND sale_limit = 1"
					named["exclusive"] = true
					if s.exclusiveIndex != "" {
						index = s.exclusiveIndex
					}
				case "shared":
					where += " AND sale_limit > 1"
					named["exclusive"] = false
				}
				// the middle row of the open leads, read as the statement's own key columns
				cols := ""
				for _, k := range s.keys {
					cols += k + ", "
				}
				sel := "SELECT " + cols + "id::text AS cid FROM (SELECT id, listing_state, purchase_count, sale_limit, current_price_paisa, last_verified_at, order_value_rank, sale_limit - purchase_count AS slots_left FROM platform.platform_leads) pl WHERE " + where +
					" ORDER BY " + s.order + " OFFSET (SELECT count(*) / 2 FROM platform.platform_leads WHERE " + where + ") LIMIT 1"
				dest := make([]any, len(s.keys)+1)
				vals := make([]any, len(s.keys)+1)
				for i := range dest {
					dest[i] = &vals[i]
				}
				if err := owner.QueryRow(t.Context(), sel).Scan(dest...); err != nil {
					t.Fatalf("pick a mid-list cursor: %v\n%s", err, sel)
				}
				for i, n := range s.names {
					named[n] = vals[i]
				}
				named["cursor_id"] = vals[len(s.keys)]
				stmt := pgtest.ShippedStatement(t, "sql/marketplace_browse.sql", s.stmt)
				plan := stmt.PlanBoth(t, conn.Conn(), tenantSeed.String(), stmt.Args(t, nil, named)...)["custom"]
				if plan == "" {
					t.Fatal("no custom plan")
				}
				found := false
				pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
					if n.IndexName == index && strings.Contains(n.IndexCond, s.keyset) {
						found = true
					}
				})
				if !found {
					t.Errorf("the keyset %q is not in the Index Cond of %s at a mid-list cursor (a Filter re-reads every earlier page):\n%s", s.keyset, index, plan)
				}
			})
		}
	}
}
