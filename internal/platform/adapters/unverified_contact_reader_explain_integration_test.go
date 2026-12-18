//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` already bound
//   execution.
// arch-test:raw-sql-justified — seeds 20,000 already-handled contacts and 300 busy ones in one statement each as the schema
//   owner for realistic statistics; the repository inserts one contact at a time.

package adapters_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// TestContactListStatements_WalkTheirIndex gates the supply console's list as it ships: each sort's statement walks its own
// index in order (idx_uvc_created for both created_at sorts, idx_uvc_callback for the callback queue), with no Seq Scan and no
// Sort, bare and with the filters that matter (a state, callback_due), over a table where the contacts staff work are a small
// part of everyone ever received. A contact's calls walk idx_vc_contact_keyset both ways.
func TestContactListStatements_WalkTheirIndex(t *testing.T) {
	// arch-test:no-parallel — full-table EXPLAIN + ANALYZE; uses TruncateAll
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	seedNewContacts(t, pool, 200)
	seedHandledContacts(t, 20000)
	seedBusyContacts(t, 300)
	sharedPG.Analyze(t, "platform.unverified_contacts")

	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	rlstest.SetSessionPlatform(t, t.Context(), conn.Conn())

	asc := map[string]any{"cursor_time": pagination.FirstPageTime(false), "cursor_id": pagination.FirstPageIDAsc}
	desc := map[string]any{"cursor_time": pagination.FirstPageTime(true), "cursor_id": uuid.Max.String()}
	now := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		stmt, index string
		cursor      map[string]any
	}{
		{"ListContactsOldest", "idx_uvc_created", asc},
		{"ListContactsNewest", "idx_uvc_created", desc},
		{"ListContactsByCallback", "idx_uvc_callback", asc},
	}
	filters := []struct {
		name string
		with map[string]any
	}{
		{"unfiltered", nil},
		{"state", map[string]any{"state": "new"}},
		{"callback_due", map[string]any{"callback_due": true}},
		{"state_geo", map[string]any{"state_geo": "Goa"}},
		{"city", map[string]any{"city": "panaji"}},
		{"created range", map[string]any{"from_at": time.Date(2025, 1, 3, 0, 0, 0, 0, time.UTC), "to_at": time.Date(2025, 1, 6, 0, 0, 0, 0, time.UTC)}},
		{"q mobile", map[string]any{"q_mobile": "+918800000007"}},
		{"q name", map[string]any{"q_name": "anil ph"}},
		{"q rare name", map[string]any{"q_name": "zubin ag"}},
		{"q name that matches nothing", map[string]any{"q_name": "zzz"}},
	}
	var rows []pgtest.SortGateRow
	for _, c := range cases {
		for _, f := range filters {
			if c.stmt == "ListContactsByCallback" && f.name == "state" {
				continue // a state other than busy cannot meet the busy-only queue: the planner folds it to no rows
			}
			named := map[string]any{"callback_due": false, "now_at": now, "page_size": int32(51)}
			for k, v := range c.cursor {
				named[k] = v
			}
			for k, v := range f.with {
				named[k] = v
			}
			want, sorts, bound, sortRows := []string{c.index}, 0, "", 0
			switch {
			case f.name == "state" && c.index == "idx_uvc_created": // one state: its own index, in order
				want = []string{"idx_uvc_state_created_keyset"}
			case f.name == "callback_due" && c.index == "idx_uvc_created": // the due callbacks are few: read from the callback index, sorted
				want, sorts, sortRows, bound = []string{"idx_uvc_callback"}, 1, pgtest.SortRowsCeiling, "the busy contacts whose callback window began: a callback worklist, a small part of the queue, never the table"
			case f.name == "city" && c.index == "idx_uvc_created": // one city: its own index, in order (a plain equality on city_key: the lower-cased city, as RLS lets only a leakproof qual be an index condition)
				want = []string{"idx_uvc_city_created"}
			case f.name == "state_geo" && c.index == "idx_uvc_created": // one state: its own index, in order
				want = []string{"idx_uvc_state_geo_created"}
			case f.name == "q mobile" && c.index == "idx_uvc_created":
				want, sorts, sortRows, bound = []string{"idx_uvc_mobile"}, 1, pgtest.SortRowsCeiling, "the contacts that ever held one mobile number: the live one and the rejected ones before it, a handful"
			case f.name == "q rare name" && c.index == "idx_uvc_created":
				want, sorts, sortRows, bound = []string{"idx_uvc_name_key"}, 1, pgtest.SortRowsCeiling, "the contacts whose name starts with a prefix that few have (about ten of 20,500 here): the name index is in name order, so the created_at order needs its Sort, which the planner takes only while it estimates the prefix small (a common prefix walks idx_uvc_created in order, row anil ph); the Sort sees the prefix's matches, never the table"
			case f.name == "q name that matches nothing" && c.index == "idx_uvc_created":
				want, sorts, sortRows, bound = []string{"idx_uvc_name_key"}, 1, pgtest.SortRowsCeiling, "the contacts whose name starts with a prefix the planner finds nearly empty: a name that matches nothing reads no row (a prefix it finds common walks idx_uvc_created)"
			}
			rows = append(rows, pgtest.SortGateRow{
				Name: c.stmt + "/" + f.name, Statement: pgtest.ShippedStatement(t, "sql/unverified_contacts.sql", c.stmt),
				Named: named, Tenant: uuid.NewString(), Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: want, WantSorts: sorts, SortBound: bound, SortRows: sortRows,
			})
		}
	}
	pgtest.SortGate(t, conn.Conn(), rows)
}

// A contact's calls are walked in either order on one index.
func TestContactCallStatements_WalkTheirIndex(t *testing.T) {
	// arch-test:no-parallel — full-table EXPLAIN + ANALYZE; uses TruncateAll
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	ids := seedNewContacts(t, pool, 5)
	sharedPG.GiveBack(t, pgtest.Rows{Table: "platform.verification_calls", Where: "true"})
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	defer func() { _ = owner.Close(context.WithoutCancel(t.Context())) }()
	if _, err := owner.Exec(t.Context(), `INSERT INTO platform.verification_calls (id, contact_id, outcome_code, logged_at, logged_by_membership_id)
		SELECT gen_random_uuid(), ($1::text[])[1 + g % 5]::uuid, 'no_answer', timestamptz '2026-01-01' + (g || ' minutes')::interval, gen_random_uuid()
		FROM generate_series(1, 5000) g`, ids); err != nil {
		t.Fatalf("seed the calls: %v", err)
	}
	sharedPG.Analyze(t, "platform.verification_calls")
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	rlstest.SetSessionPlatform(t, t.Context(), conn.Conn())

	var rows []pgtest.SortGateRow
	for stmt, cursor := range map[string]map[string]any{
		"ListContactCallsNewest": {"cursor_time": pagination.FirstPageTime(true), "cursor_id": uuid.Max.String()},
		"ListContactCallsOldest": {"cursor_time": pagination.FirstPageTime(false), "cursor_id": pagination.FirstPageIDAsc},
	} {
		named := map[string]any{"contact_id": ids[0], "page_size": int32(51)}
		for k, v := range cursor {
			named[k] = v
		}
		rows = append(rows, pgtest.SortGateRow{
			Name: stmt, Statement: pgtest.ShippedStatement(t, "sql/unverified_contacts.sql", stmt), Named: named,
			Tenant: uuid.NewString(), Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_vc_contact_keyset"},
		})
	}
	pgtest.SortGate(t, conn.Conn(), rows)
}

// The reader pages every sort, each contact once; the filters narrow it; the first page and the cursor of another sort are
// told apart by the handler (ports tests).
func TestUnverifiedContactReader_PagesEverySortAndFilters(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	newIDs := seedNewContacts(t, pool, 3) // oldest first
	seedHandledContacts(t, 2)
	idsOf := func(vs []query.UnverifiedContactView) []string {
		out := []string{}
		for _, v := range vs {
			out = append(out, v.ID)
		}
		return out
	}
	sortOf := func(key string, dir listquery.Dir) listquery.Sort { return listquery.Sort{Key: key, Dir: dir} }
	now := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	list := func(sort listquery.Sort, f query.ContactFilter, cursor pagination.Cursor, size int) []query.UnverifiedContactView {
		t.Helper()
		f.NowAt = now
		got, err := reader.ListContacts(t.Context(), sort, f, cursor, size)
		if err != nil {
			t.Fatalf("list %s: %v", sort, err)
		}
		return got
	}
	next := func(sort listquery.Sort, v query.UnverifiedContactView) pagination.Cursor {
		return pagination.Cursor{Key: sort.String(), SortValue: v.CreatedAt, ID: v.ID}
	}

	oldest := sortOf(query.SortContactCreatedAt, listquery.Asc)
	first := list(oldest, query.ContactFilter{States: []string{"new"}}, pagination.Cursor{}, 2)
	if got, want := idsOf(first), []string{newIDs[0], newIDs[1]}; !slices.Equal(got, want) {
		t.Fatalf("first page of the new queue, oldest first = %v, want %v", got, want)
	}
	if got, want := idsOf(list(oldest, query.ContactFilter{States: []string{"new"}}, next(oldest, first[1]), 2)), []string{newIDs[2]}; !slices.Equal(got, want) {
		t.Fatalf("second page of the new queue = %v, want %v", got, want)
	}
	newest := sortOf(query.SortContactCreatedAt, listquery.Desc)
	all := list(newest, query.ContactFilter{}, pagination.Cursor{}, 10)
	if len(all) != 5 {
		t.Fatalf("every state lists %d contacts, want 5: %v", len(all), idsOf(all))
	}
	if got, want := idsOf(list(newest, query.ContactFilter{}, next(newest, all[1]), 10)), idsOf(all[2:]); !slices.Equal(got, want) {
		t.Fatalf("every state after the second = %v, want %v", got, want)
	}
	if got := list(oldest, query.ContactFilter{QMobile: "+919876000001"}, pagination.Cursor{}, 10); len(got) != 1 || got[0].ID != newIDs[1] {
		t.Errorf("q by mobile = %v, want only the second contact", idsOf(got))
	}
	if got := list(oldest, query.ContactFilter{QName: "seed c"}, pagination.Cursor{}, 10); len(got) != 3 {
		t.Errorf("q by name prefix found %d, want the 3 seeded", len(got))
	}
	if got := list(oldest, query.ContactFilter{QName: "zzz"}, pagination.Cursor{}, 10); len(got) != 0 {
		t.Errorf("q by an unknown name found %d, want none", len(got))
	}
	if got := list(sortOf(query.SortContactCallbackAt, listquery.Asc), query.ContactFilter{}, pagination.Cursor{}, 10); len(got) != 0 {
		t.Errorf("the callback queue lists %d with no busy contact, want none", len(got))
	}
}

// busy contacts: callback_at orders them, callback_due keeps those whose window began.
func TestUnverifiedContactReader_CallbackQueue(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	sharedPG.GiveBack(t, pgtest.Rows{Table: "platform.unverified_contacts", Where: "true"})
	seedBusyContacts(t, 6) // callbacks one hour apart from 2026-06-01 00:00 UTC
	byCallback := listquery.Sort{Key: query.SortContactCallbackAt, Dir: listquery.Asc}
	now := time.Date(2026, 6, 1, 2, 30, 0, 0, time.UTC) // callbacks 0:00, 1:00, 2:00 are due
	got, err := reader.ListContacts(t.Context(), byCallback, query.ContactFilter{CallbackDue: true, NowAt: now}, pagination.Cursor{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("due callbacks = %d, want 3", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i].CallbackAt == nil || got[i-1].CallbackAt == nil || got[i].CallbackAt.Before(*got[i-1].CallbackAt) {
			t.Errorf("callbacks out of order at %d", i)
		}
	}
	all, err := reader.ListContacts(t.Context(), byCallback, query.ContactFilter{NowAt: now}, pagination.Cursor{}, 10)
	if err != nil || len(all) != 6 {
		t.Fatalf("the callback queue = %d, %v; want 6", len(all), err)
	}
	// the page after the third
	cursor := pagination.Cursor{Key: byCallback.String(), SortValue: *all[2].CallbackAt, ID: all[2].ID}
	rest, err := reader.ListContacts(t.Context(), byCallback, query.ContactFilter{NowAt: now}, cursor, 10)
	if err != nil || len(rest) != 3 || rest[0].ID != all[3].ID {
		t.Fatalf("after the third = %d, %v; want the other three", len(rest), err)
	}
}

// seedNewContacts adds n StateNew contacts through the repository, one second apart from 2026-06-01
// (distinct (created_at, id) keyset pairs), and returns their ids, oldest first.
func seedNewContacts(t *testing.T, pool *pgxpool.Pool, n int) []string {
	t.Helper()
	repo := adapters.NewUnverifiedContactRepository(pool, pg.NewTransactor(pool))
	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	out := make([]string, 0, n)
	for i := range n {
		createdAt := base.Add(time.Duration(i) * time.Second)
		form, err := leadform.New(leadform.Input{
			ContactName:    "Seed Contact",
			MobileE164:     "+91987600" + padDigits(i, 4),
			Email:          "seed" + padDigits(i, 4) + "@uvc.test",
			Pincode:        "411001",
			City:           "Pune",
			District:       "Pune",
			State:          "Maharashtra",
			HasDrugLicence: true,
			HasGst:         true,
			GstNumber:      "27AAAAA0000A1Z5",
			HasPan:         true,
			PanNumber:      "AAAAA0000A",
			BusinessType:   leadform.BusinessTypePCD,
			MedicineSystem: leadform.MedicineSystemAllopathic,
			ProductRanges:  []string{"Antibiotics"},
			DosageForms:    []string{"Tablet"},
			OrderValue:     leadform.OrderValueUpto25000,
			BuyTimeline:    leadform.BuyTimelineWithin15Days,
		})
		if err != nil {
			t.Fatalf("leadform.New %d: %v", i, err)
		}
		c, err := unverifiedcontact.New(unverifiedcontact.ID(ids.NewV7().String()), form, agentID, createdAt)
		if err != nil {
			t.Fatalf("unverifiedcontact.New %d: %v", i, err)
		}
		if err := repo.Add(t.Context(), c); err != nil {
			t.Fatalf("Add %d: %v", i, err)
		}
		out = append(out, c.ID().String())
	}
	return out
}

// seedHandledContacts writes n already verified or rejected contacts (created in 2025, before every
// new one) as the schema owner, and gives the whole table back when the test ends: the tests that call
// it own the table (TruncateAll). Realistic statistics: the queue of new contacts is a small part of
// every contact ever received. Planned on 200 rows that all matched the filter, a scan and a sort cost
// less than the walk, and the gate held only because the application role's ANALYZE was skipped.
func seedHandledContacts(t *testing.T, n int) {
	t.Helper()
	sharedPG.GiveBack(t, pgtest.Rows{Table: "platform.unverified_contacts", Where: "true"})
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	defer func() { _ = owner.Close(context.WithoutCancel(t.Context())) }()
	if _, err := owner.Exec(t.Context(), `INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
			has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
		SELECT gen_random_uuid(), CASE WHEN g % 4 = 0 THEN 'rejected' ELSE 'verified' END,
		       CASE WHEN g % 1999 = 5 THEN 'Zubin Aggarwal' ELSE (ARRAY['Anil','Rakesh','Meera','Sunita','Vikram'])[1 + g % 5] || ' ' || (ARRAY['Pharma','Traders','Medicos'])[1 + g % 3] END,
		       '+9188' || lpad(g::text, 8, '0'), '411001',
		       (ARRAY['Pune','Panaji','Surat','Kochi','Amritsar','Delhi'])[1 + g % 6], 'Pune',
		       (ARRAY['Maharashtra','Goa','Gujarat','Kerala','Punjab','Delhi'])[1 + g % 6], true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days',
		       timestamptz '2025-01-01' + (g || ' minutes')::interval, gen_random_uuid()
		FROM generate_series(1, $1::int) g`, n); err != nil {
		t.Fatalf("seed the handled contacts: %v", err)
	}
}

// padDigits returns n as a zero-padded width-digit string for unique mobile +
// email seeding (good for up to 10^width-1 rows).
func padDigits(n, width int) string {
	s := ""
	for i := range width {
		_ = i
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

// seedBusyContacts writes n busy contacts as the schema owner, callbacks one hour apart from 2026-06-01 00:00 UTC (each window an
// hour long), on top of what the table holds; the test owns the table (TruncateAll).
func seedBusyContacts(t *testing.T, n int) {
	t.Helper()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	defer func() { _ = owner.Close(context.WithoutCancel(t.Context())) }()
	if _, err := owner.Exec(t.Context(), `INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
			has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id,
			busy_callback_at, busy_callback_end_at)
		SELECT gen_random_uuid(), 'busy', 'Busy Contact', '+9177' || lpad(g::text, 8, '0'), '411001',
		       'Pune', 'Pune', 'Maharashtra', true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days',
		       timestamptz '2026-05-30' + (g || ' minutes')::interval, gen_random_uuid(),
		       timestamptz '2026-06-01' + ((g - 1) || ' hours')::interval, timestamptz '2026-06-01' + (g || ' hours')::interval
		FROM generate_series(1, $1::int) g`, n); err != nil {
		t.Fatalf("seed the busy contacts: %v", err)
	}
}

// TestContactListStatements_SeekAtAMidListCursor plans each sort of the supply console's list at a cursor taken from the middle of
// what the sort lists (a real row, not the first page's open bound) and requires the keyset in the Index Cond of the sort's index:
// a keyset kept as a Filter would re-read every earlier page on each page.
func TestContactListStatements_SeekAtAMidListCursor(t *testing.T) {
	// arch-test:no-parallel — full-table EXPLAIN + ANALYZE; uses TruncateAll
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	seedNewContacts(t, pool, 200)
	seedHandledContacts(t, 20000)
	seedBusyContacts(t, 300)
	sharedPG.Analyze(t, "platform.unverified_contacts")
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	rlstest.SetSessionPlatform(t, t.Context(), conn.Conn())
	owner := ownerConn(t)
	now := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct{ stmt, index, col, order, where, keyset string }{
		{"ListContactsOldest", "idx_uvc_created", "created_at", "created_at ASC, id ASC", "true", "ROW(created_at, id) >"},
		{"ListContactsNewest", "idx_uvc_created", "created_at", "created_at DESC, id DESC", "true", "ROW(created_at, id) <"},
		{"ListContactsByCallback", "idx_uvc_callback", "busy_callback_at", "busy_callback_at ASC, id ASC", "state = 'busy'", "ROW(busy_callback_at, id) >"},
	} {
		// arch-test:serial — the subtests plan on one pooled connection
		t.Run(c.stmt, func(t *testing.T) {
			var at time.Time
			var id string
			sel := "SELECT " + c.col + ", id::text FROM platform.unverified_contacts WHERE " + c.where + " ORDER BY " + c.order +
				" OFFSET (SELECT count(*) / 2 FROM platform.unverified_contacts WHERE " + c.where + ") LIMIT 1"
			if err := owner.QueryRow(t.Context(), sel).Scan(&at, &id); err != nil {
				t.Fatalf("pick a mid-list cursor: %v\n%s", err, sel)
			}
			stmt := pgtest.ShippedStatement(t, "sql/unverified_contacts.sql", c.stmt)
			named := map[string]any{"callback_due": false, "now_at": now, "page_size": int32(51), "cursor_time": at, "cursor_id": id}
			plan := stmt.PlanBoth(t, conn.Conn(), uuid.NewString(), stmt.Args(t, nil, named)...)["custom"]
			found := false
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				found = found || (n.IndexName == c.index && strings.Contains(n.IndexCond, c.keyset))
			})
			if !found {
				t.Errorf("the keyset %q is not in the Index Cond of %s at a mid-list cursor:\n%s", c.keyset, c.index, plan)
			}
		})
	}
}
