//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.
// arch-test:raw-sql-justified — seeds thousands of contacts in a statement as the schema owner (ties in created_at, a state mix, busy
//   callbacks, the holders of one number) and reads the whole list in one statement as the reference; the repository writes one contact at a time.

package adapters_test

import (
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// pagedIDs reads the whole list page by page through the handler, as the HTTP layer does (the cursor is encoded and decoded between pages,
// by the sort's own kind), and answers every id in the order it was read, with the number of pages it took. A page that comes back with an id
// already read is a repeat and fails the test at once; the caller compares the sequence with one unpaged read of the same filter, so a skipped
// row shows too.
func pagedIDs(t *testing.T, reader *adapters.UnverifiedContactReader, sort listquery.Sort, f query.ContactFilter, size int) (got []string, pages int) {
	t.Helper()
	now := nowUTC // the instant "due" is judged at: the filter's, when it names one
	if !f.NowAt.IsZero() {
		now = func() time.Time { return f.NowAt }
	}
	handler := query.NewListUnverifiedContactsHandler(reader, now)
	kind := pagination.ValueTime
	if sort.Key == query.SortContactName {
		kind = pagination.ValueText
	}
	seen := map[string]bool{}
	var cursor pagination.Cursor
	for pages < 400 {
		page, err := handler.Handle(t.Context(), query.ListUnverifiedContactsQuery{Sort: sort, Filter: f, Cursor: cursor, PageSize: size})
		if err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		pages++
		for _, v := range page.Items {
			if seen[v.ID] {
				t.Fatalf("page %d repeats %s (%s)", pages, v.ID, v.ContactName)
			}
			seen[v.ID] = true
			got = append(got, v.ID)
		}
		if !page.HasMore {
			return got, pages
		}
		if cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindPlatform(pagination.ListPlatformUnverifiedContacts), sort.String(), kind); err != nil {
			t.Fatalf("page %d: next_cursor does not decode for %s: %v", pages, sort, err)
		}
	}
	t.Fatalf("the list did not end in %d pages", pages)
	return nil, pages
}

// unpaged is the reference: every id the statement answers, in its order (the statement is the same filter as plain SQL).
func unpaged(t *testing.T, sql string, args ...any) []string {
	t.Helper()
	rows, err := ownerConn(t).Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatalf("reference read: %v\n%s", err, sql)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func sortOf(key string, dir listquery.Dir) listquery.Sort { return listquery.Sort{Key: key, Dir: dir} }

// seedTied writes n contacts seven to a created_at (so the thousandth row scanned is in the middle of a group of ties), named "Plain
// Contact" but at the rare positions "Rare Pharma", in the states verified and rejected three to one.
func seedTied(t *testing.T, n int, rare []int) {
	t.Helper()
	sharedPG.TruncateAll(t)
	if _, err := ownerConn(t).Exec(t.Context(), `INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
			has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
		SELECT gen_random_uuid(), CASE WHEN g % 4 = 0 THEN 'rejected' ELSE 'verified' END, CASE WHEN g = ANY($2::int[]) THEN 'Rare Pharma' ELSE 'Plain Contact' END,
		       '+9166' || lpad(g::text, 8, '0'), '411001', 'Pune', 'Pune', 'Maharashtra', true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days',
		       timestamptz '2026-06-01' + ((g / 7) || ' minutes')::interval, gen_random_uuid()
		FROM generate_series(1, $1::int) g`, n, rare); err != nil {
		t.Fatalf("seed: %v", err)
	}
	sharedPG.Analyze(t, "platform.unverified_contacts")
}

// Walked page by page, the list answers every match once, in the reference order, whatever the ties and the scan budget do: rows sharing one
// created_at across the thousandth row scanned, a name that is rare, both directions. A skipped row is a gap against the unpaged read; a
// repeated row fails in the pager.
func TestContactList_PagedWalkEqualsOneUnpagedReadAcrossTiesAndTheBudget(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	rare := []int{500, 999, 1000, 1001, 1002, 1500, 2399, 2400, 2500}
	seedTied(t, 2600, rare)
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	for _, tc := range []struct {
		name  string
		sort  listquery.Sort
		f     query.ContactFilter
		sql   string
		pages int // at least: the budget forces short pages
	}{
		{"oldest first", sortOf(query.SortContactCreatedAt, listquery.Asc), query.ContactFilter{QName: "rare"},
			`SELECT id::text FROM platform.unverified_contacts WHERE contact_name_key LIKE 'rare%' ORDER BY created_at, id`, 3},
		{"newest first", sortOf(query.SortContactCreatedAt, listquery.Desc), query.ContactFilter{QName: "rare"},
			`SELECT id::text FROM platform.unverified_contacts WHERE contact_name_key LIKE 'rare%' ORDER BY created_at DESC, id DESC`, 3},
		{"name order", sortOf(query.SortContactName, listquery.Asc), query.ContactFilter{QName: "plain"},
			`SELECT id::text FROM platform.unverified_contacts WHERE contact_name_key LIKE 'plain%' ORDER BY contact_name_key, id`, 1},
		{"one state, oldest first", sortOf(query.SortContactCreatedAt, listquery.Asc), query.ContactFilter{States: []string{"rejected"}, QName: "rare"},
			`SELECT id::text FROM platform.unverified_contacts WHERE state = 'rejected' AND contact_name_key LIKE 'rare%' ORDER BY created_at, id`, 1},
		{"two states merge their walks, oldest first", sortOf(query.SortContactCreatedAt, listquery.Asc), query.ContactFilter{States: []string{"verified", "rejected"}, QName: "rare"},
			`SELECT id::text FROM platform.unverified_contacts WHERE state IN ('verified','rejected') AND contact_name_key LIKE 'rare%' ORDER BY created_at, id`, 3},
		{"two states merge their walks, newest first", sortOf(query.SortContactCreatedAt, listquery.Desc), query.ContactFilter{States: []string{"verified", "rejected"}, QName: "rare"},
			`SELECT id::text FROM platform.unverified_contacts WHERE state IN ('verified','rejected') AND contact_name_key LIKE 'rare%' ORDER BY created_at DESC, id DESC`, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := unpaged(t, tc.sql)
			if len(want) == 0 {
				t.Fatal("the reference found nothing: the test proves nothing")
			}
			tc.f.NowAt = nowUTC()
			got, pages := pagedIDs(t, reader, tc.sort, tc.f, 51)
			if !slices.Equal(got, want) {
				t.Fatalf("paged read = %d ids, one unpaged read = %d; the sequences differ (a skipped or misplaced row)\npaged:   %v\nunpaged: %v", len(got), len(want), got, want)
			}
			if pages < tc.pages {
				t.Errorf("the walk took %d pages, want at least %d: the budget must have forced short pages, or the test proves nothing about it", pages, tc.pages)
			}
		})
	}
}

// The callback queue over more busy contacts than the budget, narrowed by a name and by callback_due: every match once, in callback order.
func TestContactList_TheCallbackQueueWalksPastItsBudget(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	seedBudgetContacts(t, 2200, []int{100, 1200, 2100})
	if _, err := ownerConn(t).Exec(t.Context(), `UPDATE platform.unverified_contacts SET state = 'busy', busy_callback_at = created_at + interval '1 day',
			busy_callback_end_at = created_at + interval '1 day 1 hour'`); err != nil {
		t.Fatal(err)
	}
	sharedPG.Analyze(t, "platform.unverified_contacts")
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	byCallback := sortOf(query.SortContactCallbackAt, listquery.Asc)
	cutoff := time.Date(2026, 6, 2, 20, 0, 0, 0, time.UTC) // the callbacks of the first 1,200 contacts are due
	for _, tc := range []struct {
		name string
		f    query.ContactFilter
		sql  string
		args []any
	}{
		{"a name", query.ContactFilter{QName: "rare"},
			`SELECT id::text FROM platform.unverified_contacts WHERE state = 'busy' AND contact_name_key LIKE 'rare%' ORDER BY busy_callback_at, id`, nil},
		{"a name and callback_due", query.ContactFilter{QName: "rare", CallbackDue: true, NowAt: cutoff},
			`SELECT id::text FROM platform.unverified_contacts WHERE state = 'busy' AND contact_name_key LIKE 'rare%' AND busy_callback_at <= $1 ORDER BY busy_callback_at, id`, []any{cutoff}},
		{"every busy contact", query.ContactFilter{}, `SELECT id::text FROM platform.unverified_contacts WHERE state = 'busy' ORDER BY busy_callback_at, id`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := unpaged(t, tc.sql, tc.args...)
			f := tc.f
			if f.NowAt.IsZero() {
				f.NowAt = nowUTC()
			}
			got, pages := pagedIDs(t, reader, byCallback, f, 51)
			if !slices.Equal(got, want) || len(want) == 0 {
				t.Fatalf("paged = %d ids, unpaged = %d; want the same sequence, not empty", len(got), len(want))
			}
			if tc.f.QName != "" && pages < 2 {
				t.Errorf("only %d pages: the budget did not force a short page", pages)
			}
		})
	}
}

// callback_due as a residual of the created_at walk (a due callback is a busy contact whose window began) over a table that holds more
// rows than the budget before the first of them.
func TestContactList_CallbackDueIsAResidualOfTheCreatedWalk(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	seedBudgetContacts(t, 2400, nil)
	if _, err := ownerConn(t).Exec(t.Context(), `UPDATE platform.unverified_contacts SET state = 'busy', busy_callback_at = timestamptz '2026-05-01',
			busy_callback_end_at = timestamptz '2026-05-01 01:00' WHERE mobile_e164 IN ('+916600001500', '+916600001501', '+916600002300')`); err != nil {
		t.Fatal(err)
	}
	sharedPG.Analyze(t, "platform.unverified_contacts")
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
		order := map[listquery.Dir]string{listquery.Asc: "created_at, id", listquery.Desc: "created_at DESC, id DESC"}[dir]
		want := unpaged(t, `SELECT id::text FROM platform.unverified_contacts WHERE state = 'busy' AND busy_callback_at <= now() ORDER BY `+order)
		got, _ := pagedIDs(t, reader, sortOf(query.SortContactCreatedAt, dir), query.ContactFilter{CallbackDue: true, NowAt: nowUTC()}, 51)
		if len(want) != 3 || !slices.Equal(got, want) {
			t.Errorf("%s: paged = %v, unpaged = %v; want the three due contacts, the same", dir, got, want)
		}
	}
}

// The holders of one number, sixty of them with the live one last, are paged in both created orders, each once.
func TestContactList_TheHoldersOfANumberPageInEitherOrder(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	sharedPG.TruncateAll(t)
	seedMobileHolders(t, gateSixtyHolders, 60)
	sharedPG.Analyze(t, "platform.unverified_contacts")
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
		order := map[listquery.Dir]string{listquery.Asc: "created_at, id", listquery.Desc: "created_at DESC, id DESC"}[dir]
		want := unpaged(t, `SELECT id::text FROM platform.unverified_contacts WHERE mobile_e164 = $1 ORDER BY `+order, gateSixtyHolders)
		got, pages := pagedIDs(t, reader, sortOf(query.SortContactCreatedAt, dir), query.ContactFilter{QMobile: gateSixtyHolders, NowAt: nowUTC()}, 25)
		if len(want) != 60 || !slices.Equal(got, want) || pages != 3 {
			t.Errorf("%s: paged %d ids in %d pages, unpaged %d; want the 60 holders in 3 pages, the same order", dir, len(got), pages, len(want))
		}
		var live string
		if err := ownerConn(t).QueryRow(t.Context(), `SELECT id::text FROM platform.unverified_contacts WHERE mobile_e164 = $1 AND state = 'verified'`, gateSixtyHolders).Scan(&live); err != nil {
			t.Fatal(err)
		}
		if at := slices.Index(got, live); at < 0 || (dir == listquery.Asc && at != 59) || (dir == listquery.Desc && at != 0) {
			t.Errorf("%s: the live holder is at %d, want it last (oldest first) or first (newest first)", dir, at)
		}
	}
	// the callback queue lists no number: the HTTP view refuses it; the reader refuses it too
	if _, err := reader.ListContacts(t.Context(), sortOf(query.SortContactCallbackAt, listquery.Asc), query.ContactFilter{QMobile: gateSixtyHolders, NowAt: nowUTC()}, pagination.Cursor{}, 51); err == nil {
		t.Error("a number in the callback queue was read, want a refusal")
	}
}

// The cursor of a page stands on the key the walk scanned, never on the row as read afterwards: a call logged on the last row of the
// page clears its callback (the contact is no longer busy) before the next page is asked for, and the next page still resumes right after
// that row's place in the queue, with no repeat and no skip. A cursor taken from the re-read row would have carried its created_at.
func TestContactList_ACallbackThatChangesBetweenPagesDoesNotMoveTheCursor(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	sharedPG.TruncateAll(t)
	seedBusyContacts(t, 120)
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	handler := query.NewListUnverifiedContactsHandler(reader, nowUTC)
	byCallback := sortOf(query.SortContactCallbackAt, listquery.Asc)
	want := unpaged(t, `SELECT id::text FROM platform.unverified_contacts WHERE state = 'busy' ORDER BY busy_callback_at, id`)
	first, err := handler.Handle(t.Context(), query.ListUnverifiedContactsQuery{Sort: byCallback, Filter: query.ContactFilter{}, PageSize: 50})
	if err != nil || len(first.Items) != 50 || !first.HasMore {
		t.Fatalf("first page = %d items, more %v, %v", len(first.Items), first.HasMore, err)
	}
	last := first.Items[49].ID
	if last != want[49] {
		t.Fatalf("the page ends at %s, want %s", last, want[49])
	}
	// a call is logged on the last row (it is verified, its callback cleared) and another row's callback is moved a day on
	if _, err := ownerConn(t).Exec(t.Context(), `UPDATE platform.unverified_contacts SET state = 'verified', busy_callback_at = NULL, busy_callback_end_at = NULL WHERE id = $1`, last); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerConn(t).Exec(t.Context(), `UPDATE platform.unverified_contacts SET busy_callback_at = busy_callback_at + interval '1 day', busy_callback_end_at = busy_callback_end_at + interval '1 day' WHERE id = $1`, want[10]); err != nil {
		t.Fatal(err)
	}
	cursor, err := pagination.DecodeFor(first.NextCursor, pagination.BindPlatform(pagination.ListPlatformUnverifiedContacts), byCallback.String(), pagination.ValueTime)
	if err != nil {
		t.Fatal(err)
	}
	second, err := handler.Handle(t.Context(), query.ListUnverifiedContactsQuery{Sort: byCallback, Filter: query.ContactFilter{}, Cursor: cursor, PageSize: 50})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(second.Items))
	for _, v := range second.Items {
		got = append(got, v.ID)
	}
	var wantNext []string
	for _, id := range want[50:] {
		if id != want[10] { // the moved row is behind the others now
			wantNext = append(wantNext, id)
		}
	}
	wantNext = append(wantNext, want[10])
	if !slices.Equal(got, wantNext[:min(50, len(wantNext))]) {
		t.Fatalf("second page = %v\nwant       %v\n(the cursor must stand on the walk's key of the last row, not on the row as it reads now)", got, wantNext)
	}
}

// The detail names at most MaxContactDuplicates other holders of the number, oldest first, and says there are more: a number held sixty
// times (a mistyped number on a whole import) does not make one record read answer sixty rows.
func TestContactDetail_TheHoldersOfANumberAreCapped(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	sharedPG.TruncateAll(t)
	seedMobileHolders(t, gateSixtyHolders, 60)
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	var id string
	if err := ownerConn(t).QueryRow(t.Context(), `SELECT id::text FROM platform.unverified_contacts WHERE mobile_e164 = $1 AND state = 'verified'`, gateSixtyHolders).Scan(&id); err != nil {
		t.Fatal(err)
	}
	d, err := reader.GetContact(t.Context(), unverifiedcontact.ID(id))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Duplicates) != query.MaxContactDuplicates || !d.DuplicatesMore {
		t.Errorf("%d holders, more %v; want %d and more", len(d.Duplicates), d.DuplicatesMore, query.MaxContactDuplicates)
	}
}
