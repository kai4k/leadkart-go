//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn timeouts bound execution.
// arch-test:raw-sql-reason — seeds 5,000 leads and their contacts in a few statements as the schema owner, copied from one
//   real row each, for realistic statistics; the repositories write one lead at a time.

package adapters_test

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// TestCatalogueStatements_WalkTheirSortIndex plans each shipped catalogue statement, as the reader runs it (custom plans, in the
// platform's scope), beside a realistic table (5,000 leads, a third sold out, a tenth unlisted): each of the three sorts walks its
// own plain index in order, with no filter and with each filter alone, with no Seq Scan and no Sort.
func TestCatalogueStatements_WalkTheirSortIndex(t *testing.T) {
	t.Parallel()
	// arch-test:no-parallel — plans on one owner connection and ANALYZEs the tables
	seedBrowseGate(t)
	// a third of the leads were verified by batch, as a staff call or an approved upload both exist in the table
	execAll(t, ownerConn(t), uuid.NewString(), `UPDATE platform.platform_leads SET verified_via = 'batch' WHERE right(mobile_e164, 1) IN ('1', '4', '7')`)
	sharedPG.Analyze(t, "platform.platform_leads")
	conn, err := platformPool(t).Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	rlstest.SetSessionPlatform(t, t.Context(), conn.Conn())

	first := pagination.FirstPageTime(true)
	type sortCase struct {
		stmt       string
		indexes    []string
		stateIndex string
		cursor     map[string]any
	}
	sorts := []sortCase{
		{"ListCatalogueNewest", []string{"idx_pl_cat_verified"}, "idx_pl_cat_state_verified", map[string]any{"cursor_time": first, "cursor_id": uuid.Max.String()}},
		{"ListCatalogueMostBought", []string{"idx_pl_cat_bought"}, "idx_pl_cat_state_bought", map[string]any{"cursor_num": int64(math.MaxInt64), "cursor_id": uuid.Max.String()}},
		{"ListCatalogueFewestSlots", []string{"idx_pl_cat_slots"}, "idx_pl_cat_state_slots", map[string]any{"cursor_num": int64(-1), "cursor_id": pagination.FirstPageIDAsc}},
	}
	one := func(k string, v any) map[string]any { return map[string]any{k: v} }
	filters := []struct {
		name string
		with map[string]any
	}{
		{"unfiltered", nil},
		{"unlisted", one("listing_state", "unlisted")},
		{"listed", one("listing_state", "listed")},
		{"open", one("open", true)},
		{"sold out", one("open", false)},
		{"tier", one("tiers", []string{"premium"})},
		{"verified via", one("verified_vias", []string{"batch"})},
		{"gst verified", one("gst_verified", true)},
		{"verified from", one("from_at", time.Date(2026, 5, 22, 0, 0, 0, 0, time.UTC))},
		{"verified to", one("to_at", time.Date(2026, 5, 30, 0, 0, 0, 0, time.UTC))},
		{"search", one("q_tokens", []string{"pun"})},
	}
	var rows []pgtest.SortGateRow
	for _, s := range sorts {
		for _, flt := range filters {
			named := map[string]any{"page_size": int32(51)}
			for _, m := range []map[string]any{s.cursor, flt.with} {
				for k, v := range m {
					named[k] = v
				}
			}
			row := pgtest.SortGateRow{
				Name: s.stmt + "/" + flt.name, Statement: pgtest.ShippedStatement(t, "sql/catalogue.sql", s.stmt), Named: named,
				Tenant: uuid.NewString(), Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: append(slices.Clone(s.indexes), "idx_lp_tenant_purchased"),
			}
			if flt.name == "listed" || flt.name == "unlisted" {
				row.WantIndexes = []string{s.stateIndex, "idx_lp_tenant_purchased"}
			}
			rows = append(rows, row)
		}
	}
	for _, flt := range filters {
		if flt.name == "search" {
			continue // a number is searched alone
		}
		named := map[string]any{"mobile": "+919900000007", "page_size": int32(51)}
		for k, v := range flt.with {
			named[k] = v
		}
		rows = append(rows, pgtest.SortGateRow{
			Name: "ListCatalogueByMobile/" + flt.name, Statement: pgtest.ShippedStatement(t, "sql/catalogue.sql", "ListCatalogueByMobile"), Named: named,
			Tenant: uuid.NewString(), Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_pl_mobile", "idx_lp_tenant_purchased"}, MinRows: 0,
		})
	}
	pgtest.SortGate(t, conn.Conn(), rows)
}
