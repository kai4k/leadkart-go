//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.
// arch-test:raw-sql-justified — seeds 5,000 leads, their contacts and 3,000 purchases in a few statements as the schema
//   owner, copied from one real row each, for realistic statistics; the repositories write one lead at a time.

package adapters_test

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// TestBrowseStatements_WalkTheirSortIndex plans each shipped browse statement beside a realistic table (5,000 leads, a
// third sold out, a tenth unlisted, 3,000 purchases, a fifth of them the browsing company's own), as the reader runs it
// (custom plans), with no filter, a state filter and a search: each reads exactly its own partial index, the purchases by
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
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	defer func() { _ = owner.Close(context.WithoutCancel(t.Context())) }()
	for _, stmt := range []string{
		// contacts: copies of the real one under another id and mobile
		`INSERT INTO platform.unverified_contacts
		   SELECT (jsonb_populate_record(NULL::platform.unverified_contacts, to_jsonb(t) ||
		     jsonb_build_object('id', md5('c-' || g)::uuid, 'mobile_e164', '+9199' || lpad(g::text, 8, '0')))).*
		   FROM platform.unverified_contacts t, generate_series(1, 5000) g`,
		// leads: a tenth unlisted, three tenths sold out, the rest with slots; prices, times, states and ranks spread
		`INSERT INTO platform.platform_leads
		   SELECT (jsonb_populate_record(NULL::platform.platform_leads, to_jsonb(t) || jsonb_build_object(
		     'id', md5('l-' || g)::uuid, 'source_contact_id', md5('c-' || g)::uuid,
		     'mobile_e164', '+9199' || lpad(g::text, 8, '0'), 'phone_key', NULL,
		     'listing_state', CASE WHEN g % 10 = 0 THEN 'unlisted' ELSE 'listed' END,
		     'sale_limit', 3, 'purchase_count', CASE WHEN g % 10 BETWEEN 1 AND 3 THEN 3 ELSE g % 3 END,
		     'current_price_paisa', 20000 + (g * 37) % 90000, 'order_value_rank', g % 5,
		     'last_verified_at', timestamptz '2026-06-01' - (g || ' minutes')::interval,
		     'state_geo', (ARRAY['Maharashtra','Goa','Gujarat','Kerala','Punjab','Delhi'])[1 + g % 6],
		     'city', (ARRAY['Pune','Panaji','Surat','Kochi','Amritsar','Delhi'])[1 + g % 6],
		     'search_tokens', jsonb_build_array((ARRAY['pune','panaji','surat','kochi','amritsar','delhi'])[1 + g % 6])))).*
		   FROM platform.platform_leads t, generate_series(1, 5000) g
		   WHERE t.id = (SELECT id FROM platform.platform_leads ORDER BY created_at LIMIT 1)`,
		// purchases: a fifth of the leads by the browsing company, the rest by others
		`INSERT INTO platform.lead_purchases
		   SELECT (jsonb_populate_record(NULL::platform.lead_purchases, to_jsonb(t) || jsonb_build_object(
		     'id', md5('p-' || g)::uuid, 'lead_id', md5('l-' || g)::uuid,
		     'tenant_id', CASE WHEN g % 5 = 0 THEN $1::uuid ELSE md5('other-' || g % 7)::uuid END))).*
		   FROM platform.lead_purchases t, generate_series(1, 3000) g
		   WHERE t.id = (SELECT id FROM platform.lead_purchases LIMIT 1)`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = append(args, tenantSeed.String())
		}
		if _, err := owner.Exec(t.Context(), stmt, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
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
	filters := []struct {
		name string
		with map[string]any
	}{
		{"unfiltered", nil},
		{"state", map[string]any{"states": []string{"Maharashtra"}}},
		{"search", map[string]any{"q_tokens": []string{"pun"}}},
	}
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
			rows = append(rows, pgtest.SortGateRow{
				Name: s.stmt + "/" + flt.name, Statement: pgtest.ShippedStatement(t, "sql/marketplace_browse.sql", s.stmt),
				Named: named, Tenant: tenantSeed.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: []string{s.index, "idx_lp_lead", "idx_lp_tenant_purchased"},
			})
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
