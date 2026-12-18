//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.
// arch-test:raw-sql-justified — seeds thousands of contacts in a statement each as the schema owner for realistic statistics; the
//   repository inserts one contact at a time.

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/contactsqlgen"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// seedGateTable is the table the contact list's plan gates run on: a queue of new contacts, twenty thousand already handled over six
// cities, a small city (Margao, in Goa), fifteen hundred busy contacts, and the holders of two mobile numbers (six thousand closed twins
// of one, sixty of another, a live one last): the contacts staff work are a small part of everyone ever received.
func seedGateTable(t *testing.T) {
	t.Helper()
	seedGateRows(t)
	// the walks are index-only scans: the visibility map is what a table the autovacuum has visited has
	if _, err := ownerConn(t).Exec(t.Context(), `VACUUM (ANALYZE) platform.unverified_contacts`); err != nil {
		t.Fatalf("vacuum: %v", err)
	}
	pgtest.Seeded(t, ownerConn(t), "platform.unverified_contacts") // the VACUUM (ANALYZE) is this test's own seed
}

// seedGateRows is the rows of [seedGateTable] with no VACUUM and no ANALYZE.
func seedGateRows(t *testing.T) {
	t.Helper()
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	seedNewContacts(t, pool, 200)
	seedHandledContacts(t, 60000)
	seedBusyContacts(t, 1500)
	seedMobileHolders(t, gateManyHolders, 6000)
	seedMobileHolders(t, gateSixtyHolders, 60)
	seedDominantCity(t, 160000)
	seedDueBusyContacts(t, 1500)
	if _, err := ownerConn(t).Exec(t.Context(), `INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
			has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
		SELECT gen_random_uuid(), 'verified', 'Margao Traders', '+9155' || lpad(g::text, 8, '0'), '403601', 'Margao', 'South Goa', 'Goa',
		       true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days', timestamptz '2025-01-01' + (g * 40 || ' minutes')::interval, gen_random_uuid()
		FROM generate_series(1, 300) g`); err != nil {
		t.Fatalf("seed the small city: %v", err)
	}
}

// The mobile numbers whose holders the gate and the tests read.
const (
	gateManyHolders  = "+919000000001"
	gateSixtyHolders = "+919000000002"
)

// seedMobileHolders writes n contacts that hold one mobile number, one minute apart from 2025-01-20: all closed (rejected) but the last,
// which is the live one (verified), as a number whose contact was rejected again and again before it was verified.
func seedMobileHolders(t *testing.T, mobile string, n int) {
	t.Helper()
	if _, err := ownerConn(t).Exec(t.Context(), `INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
			has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
		SELECT gen_random_uuid(), CASE WHEN g = $2::int THEN 'verified' ELSE 'rejected' END, 'Holder ' || g, $1::text, '411001', 'Pune', 'Pune', 'Maharashtra',
		       true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days', timestamptz '2025-01-20' + (g || ' minutes')::interval, gen_random_uuid()
		FROM generate_series(1, $2::int) g`, mobile, n); err != nil {
		t.Fatalf("seed the holders of %s: %v", mobile, err)
	}
}

// gateIndex is the index each walk of each sort reads: a state is the partial index of that state (its predicate is the equality).
func gateIndex(sort listquery.Sort, selector, state string) string {
	switch sort.Key {
	case query.SortContactCallbackAt:
		return "idx_uvc_callback"
	case query.SortContactName:
		return "idx_uvc_name_key"
	}
	return map[string]string{
		"all": "idx_uvc_created", "state": "idx_uvc_" + state + "_created", "state_geo": "idx_uvc_state_geo_created",
		"city": "idx_uvc_city_created", "mobile": "idx_uvc_mobile_created",
	}[selector]
}

// gateArgs are the arguments the reader passes the statement of a sort for one walk of a request.
func gateArgs(sort listquery.Sort, f query.ContactFilter, w adapters.ContactWalkInfo, now time.Time) map[string]any {
	named := map[string]any{
		"callback_due": f.CallbackDue, "now_at": now, "page_size": int32(51), "scan_budget": int32(w.Budget), "has_residual": w.Residual,
	}
	set := func(k string, v any, ok bool) {
		if ok {
			named[k] = v
		}
	}
	if w.Selector != "state" {
		set("states", f.States, len(f.States) > 0)
	}
	set("state_geo", f.StateGeo, f.StateGeo != "")
	set("city", f.City, f.City != "")
	set("from_at", f.From, f.From != nil)
	set("to_at", f.To, f.To != nil)
	set("q_name", f.QName, f.QName != "")
	if sort.Key == query.SortContactName {
		named["cursor_text"], named["cursor_id"] = "", pagination.FirstPageIDAsc
		return named
	}
	if sort.Desc() {
		named["cursor_time"], named["cursor_id"] = pagination.FirstPageTime(true), uuid.Max.String()
	} else {
		named["cursor_time"], named["cursor_id"] = pagination.FirstPageTime(false), pagination.FirstPageIDAsc
	}
	if sort.Key == query.SortContactCreatedAt {
		named["walk"] = w.Selector
		set("walk_state", w.State, w.State != "")
		set("mobile", f.QMobile, f.QMobile != "")
	}
	return named
}

// gateKeyset is the keyset the sort's walk must carry in its index's Index Cond: a keyset that became a Filter reads the index from its start.
func gateKeyset(sort listquery.Sort) string {
	switch {
	case sort.Key == query.SortContactCallbackAt:
		return "ROW(busy_callback_at, id) >"
	case sort.Key == query.SortContactName:
		return "ROW(contact_name_key, id) >"
	case sort.Desc():
		return "ROW(created_at, id) <"
	}
	return "ROW(created_at, id) >"
}

// gateEquality is the text the equality of a walk's own index carries in its Index Cond ("" when the walk has none: a state is the predicate of its partial index).
var gateEquality = map[string]string{"state_geo": "state_geo = ", "city": "city_key = ", "mobile": "mobile_e164 = "}

// TestContactListStatements_WalkTheirIndex gates the supply console's list as it ships, on the united SortGate, for every class of request
// the filters can make: the reader plans the walks of a request (one index; the rest of the filters residuals), and each walk's statement
// must read exactly that index in order (the walk's equality and the keyset in the Index Cond, no Seq Scan, no Sort) and read at most its scan
// budget however few rows the residuals keep. The rows marked "spends" carry a residual that keeps nothing, on a seed where the index holds
// more than the budget, so the walk reads the whole budget and a filter that dropped rows under the LIMIT instead of in the index shows.
func TestContactListStatements_WalkTheirIndex(t *testing.T) {
	// arch-test:no-parallel — full-table EXPLAIN + ANALYZE; uses TruncateAll
	seedGateTable(t)
	if n := contactWalkGate(t, nil, ""); n < 100 {
		t.Fatalf("the gate planned %d rows, want its whole table of requests", n)
	}
}

// deadEntries answers the index entries a seed left dead inside one walk (the row, and the name of its shipped statement).
type deadEntries func(t *testing.T, conn *pgx.Conn, row pgtest.SortGateRow, statement string) int

// contactWalkGate plans every row of the gate on the table as it stands; dead, when set, is the dead index entries a seed left in each walk;
// staleOK, when set, is the reason the rows hold on statistics the seed left stale ([pgtest.SortGateRow.StaleStatsOK]).
func contactWalkGate(t *testing.T, dead deadEntries, staleOK string) int {
	t.Helper()
	pool := platformPool(t)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	rlstest.SetSessionPlatform(t, t.Context(), conn.Conn())

	now := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	day := func(m time.Month, d int) *time.Time { v := time.Date(2025, m, d, 0, 0, 0, 0, time.UTC); return &v }
	from, to := day(1, 3), day(1, 6)                                                                           // three days of the handled contacts
	wideFrom, wideTo := day(1, 1), day(3, 1)                                                                   // all of them
	farFrom, farTo := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2030, 2, 1, 0, 0, 0, 0, time.UTC) // no contact is that new
	oldest := listquery.Sort{Key: query.SortContactCreatedAt, Dir: listquery.Asc}
	newest := listquery.Sort{Key: query.SortContactCreatedAt, Dir: listquery.Desc}
	byCallback := listquery.Sort{Key: query.SortContactCallbackAt, Dir: listquery.Asc}
	byName := listquery.Sort{Key: query.SortContactName, Dir: listquery.Asc}
	type request struct {
		name   string
		sorts  []listquery.Sort
		f      query.ContactFilter
		spends bool // the walk reads its whole budget on this seed
	}
	created := []listquery.Sort{oldest, newest}
	one := func(s ...listquery.Sort) []listquery.Sort { return s }
	requests := []request{
		{"unfiltered", created, query.ContactFilter{}, false},
		{"created range", created, query.ContactFilter{From: from, To: to}, false},
		{"q name", created, query.ContactFilter{QName: "anil ph"}, false},
		{"q rare name", created, query.ContactFilter{QName: "zubin ag"}, false},
		{"q name that matches nothing", created, query.ContactFilter{QName: "zzz"}, true},
		{"callback_due", created, query.ContactFilter{CallbackDue: true}, false},
		{"created range and q name", created, query.ContactFilter{From: from, To: to, QName: "zzz"}, true},
		{"state", created, query.ContactFilter{States: []string{"new"}}, false},
		{"state and q name", created, query.ContactFilter{States: []string{"verified"}, QName: "zzz"}, true},
		{"state and callback_due", created, query.ContactFilter{States: []string{"verified"}, CallbackDue: true}, true},
		{"two states and q name", created, query.ContactFilter{States: []string{"verified", "rejected"}, QName: "zzz"}, true},
		{"state_geo", created, query.ContactFilter{StateGeo: "Goa"}, false},
		{"state_geo and q name", created, query.ContactFilter{StateGeo: "Goa", QName: "zzz"}, true},
		{"state_geo and callback_due", created, query.ContactFilter{StateGeo: "Goa", CallbackDue: true}, true},
		{"city", created, query.ContactFilter{City: "panaji"}, false},
		{"city and q name", created, query.ContactFilter{City: "panaji", QName: "zzz"}, true},
		{"city and callback_due", created, query.ContactFilter{City: "panaji", CallbackDue: true}, true},
		{"a small city and q name", created, query.ContactFilter{City: "margao", QName: "zzz"}, false},
		{"state and city", created, query.ContactFilter{States: []string{"new"}, City: "panaji"}, true},
		{"state and state_geo", created, query.ContactFilter{States: []string{"new"}, StateGeo: "Goa"}, true},
		{"state_geo and city that never meet", created, query.ContactFilter{StateGeo: "Goa", City: "surat"}, true},
		{"every filter", created, query.ContactFilter{States: []string{"new"}, StateGeo: "Goa", City: "panaji", CallbackDue: true, From: wideFrom, To: wideTo, QName: "zzz"}, true},
		{"a number", created, query.ContactFilter{QMobile: gateManyHolders}, false},
		{"a number and q name", created, query.ContactFilter{QMobile: gateManyHolders, QName: "zzz"}, true},
		{"a number with every filter", created, query.ContactFilter{QMobile: gateManyHolders, States: []string{"new"}, StateGeo: "Goa", City: "panaji", CallbackDue: true, From: wideFrom, To: wideTo}, true},
		{"a number with sixty holders", created, query.ContactFilter{QMobile: gateSixtyHolders}, false},

		{"callback queue", one(byCallback), query.ContactFilter{}, false},
		{"callback queue of the busy state", one(byCallback), query.ContactFilter{States: []string{"busy"}}, false},
		{"callback queue and state_geo", one(byCallback), query.ContactFilter{StateGeo: "Maharashtra"}, false},
		{"callback queue and city", one(byCallback), query.ContactFilter{City: "pune"}, false},
		{"callback queue and callback_due", one(byCallback), query.ContactFilter{CallbackDue: true}, false},
		// owner ruling 2026-12-18 (logged): the seed's due contacts match this range, so the walk stops once a page of matches is found and
		// reads what a page needs (51), under the budget; the row that spends the whole budget is the next one, whose range matches nothing
		{"callback queue and created range", one(byCallback), query.ContactFilter{From: wideFrom, To: wideTo}, false},
		{"callback queue and a created range that matches nothing", one(byCallback), query.ContactFilter{From: &farFrom, To: &farTo}, true},
		{"callback queue and q name", one(byCallback), query.ContactFilter{QName: "zzz"}, true},
		{"callback queue and state_geo and city that never meet", one(byCallback), query.ContactFilter{StateGeo: "Goa", City: "pune"}, true},
		{"callback queue with every filter", one(byCallback), query.ContactFilter{States: []string{"busy"}, StateGeo: "Maharashtra", City: "pune", From: wideFrom, To: wideTo, QName: "zzz"}, true},

		{"name search", one(byName), query.ContactFilter{QName: "anil ph"}, false},
		{"rare name search", one(byName), query.ContactFilter{QName: "zubin ag"}, false},
		{"name search that matches nothing", one(byName), query.ContactFilter{QName: "zzz"}, false},
		{"name search and state", one(byName), query.ContactFilter{QName: "anil ph", States: []string{"in_call"}}, true},
		{"name search and state_geo", one(byName), query.ContactFilter{QName: "anil ph", StateGeo: "Goa"}, false},
		{"name search and city", one(byName), query.ContactFilter{QName: "anil ph", City: "nowhere"}, true},
		{"name search and callback_due", one(byName), query.ContactFilter{QName: "anil ph", CallbackDue: true}, true},
		{"name search and created range", one(byName), query.ContactFilter{QName: "anil ph", From: day(6, 1), To: day(6, 2)}, true},
		{"name search with every filter", one(byName), query.ContactFilter{QName: "anil ph", States: []string{"in_call"}, StateGeo: "Goa", City: "panaji", CallbackDue: true, From: wideFrom, To: wideTo}, true},

		// the rows of the first fix wave as they were (the two value changes and the two removed name rows), kept beside the new ones
		{"callback queue and state_geo (Goa)", one(byCallback), query.ContactFilter{StateGeo: "Goa"}, false},
		{"callback queue and city (panaji)", one(byCallback), query.ContactFilter{City: "panaji"}, false},
		{"callback queue and q name (anil ph)", one(byCallback), query.ContactFilter{QName: "anil ph"}, false},
		{"callback queue and q rare name (zubin ag)", one(byCallback), query.ContactFilter{QName: "zubin ag"}, false},
		{"callback queue with every filter and callback_due", one(byCallback), query.ContactFilter{States: []string{"busy"}, StateGeo: "Maharashtra", City: "pune", CallbackDue: true, From: wideFrom, To: wideTo, QName: "zzz"}, true},
		{"callback queue and callback_due and q name", one(byCallback), query.ContactFilter{CallbackDue: true, QName: "zzz"}, true},

		// a dominant city and geo state (about 70% of the table), a rare one and an absent one, each as the walk of the request
		{"dominant city", created, query.ContactFilter{City: "mumbai"}, false},
		{"dominant city and q name", created, query.ContactFilter{City: "mumbai", QName: "zzz"}, true},
		{"dominant city and callback_due", created, query.ContactFilter{City: "mumbai", CallbackDue: true}, true},
		{"dominant city and state", created, query.ContactFilter{City: "mumbai", States: []string{"new"}}, true},
		{"dominant geo state", created, query.ContactFilter{StateGeo: "Maharashtra"}, false},
		{"dominant geo state and q name", created, query.ContactFilter{StateGeo: "Maharashtra", QName: "zzz"}, true},
		{"dominant geo state and callback_due", created, query.ContactFilter{StateGeo: "Maharashtra", CallbackDue: true}, true},
		{"dominant geo state and a city that is not in it", created, query.ContactFilter{StateGeo: "Maharashtra", City: "panaji"}, true},
		{"a rare city", created, query.ContactFilter{City: "margao"}, false},
		{"an absent city", created, query.ContactFilter{City: "nowhere"}, false},
		{"an absent city and q name", created, query.ContactFilter{City: "nowhere", QName: "zzz"}, false},
		{"an absent geo state", created, query.ContactFilter{StateGeo: "Nowhere"}, false},
		{"name search and dominant city", one(byName), query.ContactFilter{QName: "dominant", City: "mumbai"}, false},
		{"name search and dominant geo state", one(byName), query.ContactFilter{QName: "dominant", StateGeo: "Maharashtra"}, false},
		{"name search and callback_due over a dominant name", one(byName), query.ContactFilter{QName: "dominant", CallbackDue: true}, true},
	}
	// every state of the domain is a walk of its own partial index, with and without a residual
	for _, s := range unverifiedcontact.States() {
		spends := s == unverifiedcontact.StateVerified || s == unverifiedcontact.StateRejected || s == unverifiedcontact.StateBusy
		requests = append(requests,
			request{"every state: " + string(s), created, query.ContactFilter{States: []string{string(s)}}, false},
			request{"every state: " + string(s) + " and q name", created, query.ContactFilter{States: []string{string(s)}, QName: "zzz"}, spends},
		)
	}
	var rows []pgtest.SortGateRow
	for _, r := range requests {
		for _, sort := range r.sorts {
			walks, err := adapters.ContactWalks(sort, r.f)
			if err != nil {
				t.Fatalf("%s %s: %v", sort, r.name, err)
			}
			for _, w := range walks {
				index := gateIndex(sort, w.Selector, w.State)
				stmt := map[string]string{"created_at:asc": "ListContactsOldest", "created_at:desc": "ListContactsNewest", "callback_at:asc": "ListContactsByCallback", "contact_name:asc": "ListContactsByName"}[sort.String()]
				keyset := gateKeyset(sort)
				row := pgtest.SortGateRow{
					Name: stmt + "/" + r.name + "/" + w.Selector + " " + w.State, Statement: pgtest.ShippedStatement(t, "sql/unverified_contacts.sql", stmt),
					Named: gateArgs(sort, r.f, w, now), Tenant: uuid.NewString(), Modes: []pgtest.PlanMode{pgtest.Custom},
					WantIndexes: []string{index}, ScanBudget: w.Budget,
					PlanChecks: []func(testing.TB, pgtest.PlanMode, string){func(t testing.TB, _ pgtest.PlanMode, plan string) {
						t.Helper()
						for _, want := range []string{keyset, gateEquality[w.Selector]} {
							found := want == ""
							pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
								found = found || (n.IndexName == index && strings.Contains(n.IndexCond, want))
							})
							if !found {
								t.Errorf("%q is in no Index Cond of %s (it would be read as a Filter):\n%s", want, index, plan)
							}
						}
					}},
				}
				if r.spends {
					row.ScanAtLeast = w.Budget
				}
				row.StepsColumn = "scanned" // the walk's own step count: reads == steps (+ the seed's dead entries) on every row
				if dead != nil {
					row.DeadEntries = dead(t, conn.Conn(), row, stmt)
					row.DeadEntriesExact = true // the seed pins its dead versions: the count is steps + D, not up to it
				}
				if strings.Contains(r.name, "sixty") {
					row.MinRows = 1
				}
				rows = append(rows, row)
			}
		}
	}
	fiftyOneIDs := make([]string, 51)
	for i := range fiftyOneIDs {
		fiftyOneIDs[i] = uuid.NewString()
	}
	rows = append(rows, pgtest.SortGateRow{
		Name: "ListContactsByIDs", Statement: pgtest.ShippedStatement(t, "sql/unverified_contacts.sql", "ListContactsByIDs"),
		Named: map[string]any{"ids": fiftyOneIDs}, Tenant: uuid.NewString(), Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"unverified_contacts_pkey"},
	})
	for i := range rows {
		rows[i].StaleStatsOK = staleOK
	}
	pgtest.SortGate(t, conn.Conn(), rows)
	return len(rows)
}

// seedDominantCity writes n contacts of one dominant city (Mumbai, in Maharashtra): with the rest of the table, about 70% of the contacts
// hold that city and that geo state, as one metro does in a supply queue. A walk that a planner could take through idx_uvc_created with the
// city as a filter would then read 1/share times its budget in index rows. They are verified or rejected, created in 2024 (before the rest).
func seedDominantCity(t *testing.T, n int) {
	t.Helper()
	if _, err := ownerConn(t).Exec(t.Context(), `INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
			has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
		SELECT gen_random_uuid(), CASE WHEN g % 4 = 0 THEN 'rejected' ELSE 'verified' END, 'Dominant Traders', '+9144' || lpad(g::text, 8, '0'), '400001', 'Mumbai', 'Mumbai', 'Maharashtra',
		       true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days', timestamptz '2024-01-01' + (g || ' minutes')::interval, gen_random_uuid()
		FROM generate_series(1, $1::int) g`, n); err != nil {
		t.Fatalf("seed the dominant city: %v", err)
	}
}

// seedDueBusyContacts writes n busy contacts whose callback windows began long ago (hourly from 2025-06-01), so callback_due keeps more rows than
// the scan budget: a walk of the callback queue under callback_due, with a residual that keeps nothing, spends its whole budget.
func seedDueBusyContacts(t *testing.T, n int) {
	t.Helper()
	if _, err := ownerConn(t).Exec(t.Context(), `INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
			has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id,
			busy_callback_at, busy_callback_end_at)
		SELECT gen_random_uuid(), 'busy', 'Due Contact', '+9133' || lpad(g::text, 8, '0'), '411001', 'Pune', 'Pune', 'Maharashtra', true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days',
		       timestamptz '2025-02-01' + (g || ' minutes')::interval, gen_random_uuid(),
		       timestamptz '2025-06-01' + ((g - 1) || ' hours')::interval, timestamptz '2025-06-01' + (g || ' hours')::interval
		FROM generate_series(1, $1::int) g`, n); err != nil {
		t.Fatalf("seed the due busy contacts: %v", err)
	}
}

// Every state of the domain has its partial index idx_uvc_<state>_created, with the predicate of its own state: a state without one has no
// ordered index that serves it, and its walk would read the table under a filter. A state added to the domain fails here until it has one.
func TestContactListStates_EachHasItsPartialIndex(t *testing.T) {
	// arch-test:no-parallel — reads the shared schema's catalogue
	for _, s := range unverifiedcontact.States() {
		var def string
		err := ownerConn(t).QueryRow(t.Context(), `SELECT indexdef FROM pg_indexes WHERE schemaname = 'platform' AND tablename = 'unverified_contacts' AND indexname = $1`,
			"idx_uvc_"+string(s)+"_created").Scan(&def)
		if err != nil {
			t.Errorf("state %q has no idx_uvc_%s_created: %v", s, s, err)
			continue
		}
		if want := "WHERE (state = '" + string(s) + "'::text)"; !strings.Contains(def, want) {
			t.Errorf("idx_uvc_%s_created is %q, want the predicate %q", s, def, want)
		}
	}
}

// The same gate on a table whose visibility map is stale and whose pages hold dead versions: after the last VACUUM a third of the contacts
// were updated (a column no index holds), so the index-only walks fetch the heap for those rows and step over the dead entries of their old
// versions. A second snapshot, opened before the UPDATE and held to the end, pins those versions (nothing can kill, prune or vacuum them, so
// the count does not depend on what else ran), and the UPDATE asserts it was not HOT (a HOT update leaves no dead entry). Owner ruling
// 2026-12-18, strengthened by the review: the budget governs LIVE entries, and every row holds the server's count to its own step count
// plus D, the dead entries of the rows the walk stepped over: steps <= reads <= steps + D.
func TestContactListStatements_WalkTheirIndexAfterUpdatesPastTheLastVacuum(t *testing.T) {
	// arch-test:no-parallel — full-table EXPLAIN + ANALYZE; uses TruncateAll
	if n := contactGateAfterUpdates(t, true); n < 100 {
		t.Fatalf("the gate planned %d rows, want its whole table of requests", n)
	}
}

// The same gate over the statistics the update made stale (no ANALYZE after it): the table holds more pages than its statistics saw. The walk is a
// recursive LIMIT 1 seek of one index, which reads the same entries under any statistics, so every row says so (StaleStatsOK) and the gate still holds
// its plan and its exact reads on the table the planner has the wrong picture of.
func TestContactListStatements_WalkTheirIndexOnStatisticsTheUpdatesMadeStale(t *testing.T) {
	// arch-test:no-parallel — full-table EXPLAIN + ANALYZE; uses TruncateAll
	if n := contactGateAfterUpdates(t, false); n < 100 {
		t.Fatalf("the gate planned %d rows, want its whole table of requests", n)
	}
}

// contactGateAfterUpdates seeds the table, updates a third of it past the VACUUM and runs the gate; the statistics are taken again after the
// update when analyseAfter, else left as the VACUUM took them.
func contactGateAfterUpdates(t *testing.T, analyseAfter bool) int {
	t.Helper()
	seedGateTable(t)
	ctx := t.Context()
	pin, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect the pinning snapshot: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pin.Exec(context.WithoutCancel(ctx), "ROLLBACK")
		_ = pin.Close(context.WithoutCancel(ctx))
	})
	for _, stmt := range []string{"BEGIN ISOLATION LEVEL REPEATABLE READ", "SELECT 1"} {
		if _, err := pin.Exec(ctx, stmt); err != nil {
			t.Fatalf("pin the snapshot (%s): %v", stmt, err)
		}
	}
	owner := ownerConn(t)
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the update: %v", err)
	}
	tag, err := tx.Exec(ctx, `UPDATE platform.unverified_contacts SET street = $1 WHERE (hashtext(id::text) % 3) = 0`, gateUpdatedStreet)
	if err != nil {
		t.Fatalf("update past the vacuum: %v", err)
	}
	var hot, updated int64
	if err := tx.QueryRow(ctx, `SELECT pg_stat_get_xact_tuples_hot_updated(c), pg_stat_get_xact_tuples_updated(c) FROM (SELECT 'platform.unverified_contacts'::regclass::oid) x(c)`).Scan(&hot, &updated); err != nil {
		t.Fatalf("read the update's counters: %v", err)
	}
	if hot != 0 || updated != tag.RowsAffected() {
		t.Fatalf("the update was %d HOT of %d updated (%d rows): the seed must leave one dead entry per updated row, so D is exact", hot, updated, tag.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the update: %v", err)
	}
	// the update wrote 9,000 new versions: the statistics are taken again over the table the gate plans against (ANALYZE leaves the dead entries the
	// pinned snapshot holds, which the exact read count expects)
	staleOK := "the walk is a recursive LIMIT 1 seek of one index: it reads the same entries under any statistics, and this seed left them stale"
	if analyseAfter {
		pgtest.Analyze(t, owner, "platform.unverified_contacts")
		staleOK = ""
	}
	dead := func(t *testing.T, conn *pgx.Conn, row pgtest.SortGateRow, statement string) int {
		return updatedInWalk(t, conn, owner, row, statement)
	}
	return contactWalkGate(t, dead, staleOK)
}

// The same gate on a table that was loaded and analysed but never vacuumed (an import just ran: no page is marked all-visible, relallvisible is 0),
// the state in which a planner prices an index-only walk as an ordinary index scan.
//
// This was the row that went red on the window-function walks: the planner took small slices (a small city, a rare name, a number's holders,
// the `new` state) through a bitmap scan and a Sort of the whole slice, and a busy state through idx_uvc_callback, reading up to 10,000 rows
// under a budget of 1,000. The recursive LIMIT 1 seek walk is the same plan whatever the statistics and the visibility map say, so it holds.
func TestContactListStatements_WalkTheirIndexOnATableNeverVacuumed(t *testing.T) {
	// arch-test:no-parallel — full-table EXPLAIN + ANALYZE; uses TruncateAll
	seedGateRows(t)
	sharedPG.Analyze(t, "platform.unverified_contacts")
	if n := contactWalkGate(t, nil, ""); n < 100 {
		t.Fatalf("the gate planned %d rows, want its whole table of requests", n)
	}
}

// The same gate on a table whose visibility map is stale with no dead tuple behind it: a third of the contacts were row-locked after the last
// VACUUM (a lock clears the page's all-visible bit and writes no new version), so every index-only walk fetches the heap for them and the
// budget, counted in the index entries the server read, is held on its own: the heap fetch is not an index row.
func TestContactListStatements_WalkTheirIndexAfterRowLocksPastTheLastVacuum(t *testing.T) {
	// arch-test:no-parallel — full-table EXPLAIN + ANALYZE; uses TruncateAll
	seedGateTable(t)
	if _, err := ownerConn(t).Exec(t.Context(), `SELECT id FROM platform.unverified_contacts WHERE (hashtext(id::text) % 3) = 0 FOR UPDATE`); err != nil {
		t.Fatalf("lock past the vacuum: %v", err)
	}
	if n := contactWalkGate(t, nil, ""); n < 100 {
		t.Fatalf("the gate planned %d rows, want its whole table of requests", n)
	}
}

const gateUpdatedStreet = "Updated after the vacuum"

// updatedInWalk is the dead entries the seed's UPDATE left in one walk: the rows the walk stepped over (every step, from the same template as
// the shipped statement: contactsqlgen's steps variant, run with the row's own arguments) that the UPDATE touched. Each such row has one dead
// version beside its live one in every index (the update was not HOT: the seed asserts it, and a second snapshot pins the old versions, so
// nothing kills or prunes them), and the walk reads it on its way to the live one at most once.
func updatedInWalk(t *testing.T, conn *pgx.Conn, owner *pgx.Conn, row pgtest.SortGateRow, statement string) int {
	t.Helper()
	if statement == "ListContactsNewest" {
		// a descending walk meets the newer version of a key first (the UPDATE appended it after the old one on the heap, and equal keys come back
		// in descending TID order), takes it, and its next seek starts after the key, so the dead version beside it is never read
		return 0
	}
	all, err := contactsqlgen.RenderSteps()
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(all, "-- name: "+statement+"Steps :many\n")
	if !ok {
		t.Fatalf("%s: no steps statement", statement)
	}
	body, _, _ := strings.Cut(after, ";\n")
	steps := pgtest.StatementOf(body)
	rows, err := conn.Query(t.Context(), steps.SQL, steps.Args(t, nil, row.Named)...)
	if err != nil {
		t.Fatalf("%s: run the steps: %v", row.Name, err)
	}
	ids, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pgtype.UUID, error) {
		var id pgtype.UUID
		var n int32
		return id, r.Scan(&id, &n)
	})
	if err != nil {
		t.Fatalf("%s: read the steps: %v", row.Name, err)
	}
	var n int
	if err := owner.QueryRow(t.Context(), `SELECT count(*) FROM platform.unverified_contacts WHERE id = ANY($1) AND street = $2`, ids, gateUpdatedStreet).Scan(&n); err != nil {
		t.Fatalf("%s: count the updated steps: %v", row.Name, err)
	}
	return n
}
