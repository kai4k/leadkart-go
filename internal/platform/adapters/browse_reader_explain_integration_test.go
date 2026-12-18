//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.
// arch-test:raw-sql-justified — seeds 5,000 leads, their contacts and 3,000 purchases in a few statements as the schema
//   owner, copied from one real row each, for realistic statistics; the repositories write one lead at a time.

package adapters_test

import (
	"math"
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
				// holds exactly them in it. The planner still takes a Sort over it, because it estimates the exclusive set at a few dozen
				// rows (the keyset and the row-level policy are filters it prices by default) and a Sort that small beats the hash join
				// it then picks (a hash join keeps no order). It walks the index once it estimates more: the Sort is the set the planner
				// finds small, never a table.
				row.WantIndexes, row.WantSorts = []string{"idx_pl_open_exclusive_slots", "idx_lp_tenant_purchased"}, 1
				row.SortBound = "the open exclusive leads the company does not hold: the exclusive tier, a small part of the open leads, read from its own partial index"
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
