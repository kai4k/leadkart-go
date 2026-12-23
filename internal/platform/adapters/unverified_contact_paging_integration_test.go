//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn timeouts bound execution.

package adapters_test

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/leadkart/leadkart-go/internal/common/listquery"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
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

// refOwner is the schema owner's typed queries: the seeds, the forced states and the unpaged references of this file's walks.
func refOwner(t *testing.T) *ownerseed.Queries { t.Helper(); return ownerseed.New(ownerConn(t)) }

// unpaged is the reference: every id the statement answers, in its order (the statement is the same filter as one unpaged read).
func unpaged(t *testing.T, ids []string, err error) []string {
	t.Helper()
	if err != nil {
		t.Fatalf("reference read: %v", err)
	}
	return ids
}

func ptr[T any](v T) *T { return &v }

func dueAt(at time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: at, Valid: true} }

// createdIDs is the unpaged read of a created_at walk in dir, narrowed by states, a name prefix, a mobile and a due instant.
func createdIDs(t *testing.T, dir listquery.Dir, states []string, name, mobile *string, due pgtype.Timestamptz) []string {
	t.Helper()
	if dir == listquery.Asc {
		ids, err := refOwner(t).ContactIDsByCreatedAsc(t.Context(), ownerseed.ContactIDsByCreatedAscParams{States: states, NamePrefix: name, Mobile: mobile, DueAt: due})
		return unpaged(t, ids, err)
	}
	ids, err := refOwner(t).ContactIDsByCreatedDesc(t.Context(), ownerseed.ContactIDsByCreatedDescParams{States: states, NamePrefix: name, Mobile: mobile, DueAt: due})
	return unpaged(t, ids, err)
}

func pgUUID(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	var u pgtype.UUID
	if err := u.Scan(s); err != nil {
		t.Fatal(err)
	}
	return u
}

func sortOf(key string, dir listquery.Dir) listquery.Sort { return listquery.Sort{Key: key, Dir: dir} }

// seedTied writes n contacts seven to a created_at (so the thousandth row scanned is in the middle of a group of ties), named "Plain
// Contact" but at the rare positions "Rare Pharma", in the states verified and rejected three to one.
func seedTied(t *testing.T, n int, rare []int) {
	t.Helper()
	r := make([]int32, len(rare))
	for i, v := range rare {
		r[i] = int32(v)
	}
	if err := refOwner(t).SeedTiedContacts(t.Context(), ownerseed.SeedTiedContactsParams{Rare: r, N: int32(n)}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	sharedPG.Analyze(t, "platform.unverified_contacts")
}

// Walked page by page, the list answers every match once, in the reference order, whatever the ties and the scan budget do: rows sharing one
// created_at across the thousandth row scanned, a name that is rare, both directions. A skipped row is a gap against the unpaged read; a
// repeated row fails in the pager.
func TestContactList_PagedWalkEqualsOneUnpagedReadAcrossTiesAndTheBudget(t *testing.T) {
	t.Parallel()
	rare := []int{500, 999, 1000, 1001, 1002, 1500, 2399, 2400, 2500}
	seedTied(t, 2600, rare)
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	for _, tc := range []struct {
		name  string
		sort  listquery.Sort
		f     query.ContactFilter
		ref   func(t *testing.T) []string
		pages int // at least: the budget forces short pages
	}{
		{"oldest first", sortOf(query.SortContactCreatedAt, listquery.Asc), query.ContactFilter{QName: "rare"},
			func(t *testing.T) []string {
				return createdIDs(t, listquery.Asc, nil, ptr("rare"), nil, pgtype.Timestamptz{})
			}, 3},
		{"newest first", sortOf(query.SortContactCreatedAt, listquery.Desc), query.ContactFilter{QName: "rare"},
			func(t *testing.T) []string {
				return createdIDs(t, listquery.Desc, nil, ptr("rare"), nil, pgtype.Timestamptz{})
			}, 3},
		{"name order", sortOf(query.SortContactName, listquery.Asc), query.ContactFilter{QName: "plain"},
			func(t *testing.T) []string {
				ids, err := refOwner(t).ContactIDsByName(t.Context(), "plain")
				return unpaged(t, ids, err)
			}, 1},
		{"one state, oldest first", sortOf(query.SortContactCreatedAt, listquery.Asc), query.ContactFilter{States: []string{"rejected"}, QName: "rare"},
			func(t *testing.T) []string {
				return createdIDs(t, listquery.Asc, []string{"rejected"}, ptr("rare"), nil, pgtype.Timestamptz{})
			}, 1},
		{"two states merge their walks, oldest first", sortOf(query.SortContactCreatedAt, listquery.Asc), query.ContactFilter{States: []string{"verified", "rejected"}, QName: "rare"},
			func(t *testing.T) []string {
				return createdIDs(t, listquery.Asc, []string{"verified", "rejected"}, ptr("rare"), nil, pgtype.Timestamptz{})
			}, 3},
		{"two states merge their walks, newest first", sortOf(query.SortContactCreatedAt, listquery.Desc), query.ContactFilter{States: []string{"verified", "rejected"}, QName: "rare"},
			func(t *testing.T) []string {
				return createdIDs(t, listquery.Desc, []string{"verified", "rejected"}, ptr("rare"), nil, pgtype.Timestamptz{})
			}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := tc.ref(t)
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
	t.Parallel()
	seedBudgetContacts(t, 2200, []int{100, 1200, 2100})
	if err := refOwner(t).MakeAllContactsBusyADayAfterCreation(t.Context()); err != nil {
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
		ref  func(t *testing.T) []string
	}{
		{"a name", query.ContactFilter{QName: "rare"}, func(t *testing.T) []string {
			ids, err := refOwner(t).BusyContactIDsByCallback(t.Context(), ownerseed.BusyContactIDsByCallbackParams{NamePrefix: ptr("rare")})
			return unpaged(t, ids, err)
		}},
		{"a name and callback_due", query.ContactFilter{QName: "rare", CallbackDue: true, NowAt: cutoff}, func(t *testing.T) []string {
			ids, err := refOwner(t).BusyContactIDsByCallback(t.Context(), ownerseed.BusyContactIDsByCallbackParams{NamePrefix: ptr("rare"), DueAt: dueAt(cutoff)})
			return unpaged(t, ids, err)
		}},
		{"every busy contact", query.ContactFilter{}, func(t *testing.T) []string {
			ids, err := refOwner(t).BusyContactIDsByCallback(t.Context(), ownerseed.BusyContactIDsByCallbackParams{})
			return unpaged(t, ids, err)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := tc.ref(t)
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
	t.Parallel()
	seedBudgetContacts(t, 2400, nil)
	if err := refOwner(t).MakeContactsOfMobilesBusyLongAgo(t.Context(), []string{"+916600001500", "+916600001501", "+916600002300"}); err != nil {
		t.Fatal(err)
	}
	sharedPG.Analyze(t, "platform.unverified_contacts")
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
		want := createdIDs(t, dir, nil, nil, nil, dueAt(time.Now()))
		got, _ := pagedIDs(t, reader, sortOf(query.SortContactCreatedAt, dir), query.ContactFilter{CallbackDue: true, NowAt: nowUTC()}, 51)
		if len(want) != 3 || !slices.Equal(got, want) {
			t.Errorf("%s: paged = %v, unpaged = %v; want the three due contacts, the same", dir, got, want)
		}
	}
}

// The holders of one number, sixty of them with the live one last, are paged in both created orders, each once.
func TestContactList_TheHoldersOfANumberPageInEitherOrder(t *testing.T) {
	t.Parallel()
	seedMobileHolders(t, gateSixtyHolders, 60)
	sharedPG.Analyze(t, "platform.unverified_contacts")
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
		want := createdIDs(t, dir, nil, nil, ptr(gateSixtyHolders), pgtype.Timestamptz{})
		got, pages := pagedIDs(t, reader, sortOf(query.SortContactCreatedAt, dir), query.ContactFilter{QMobile: gateSixtyHolders, NowAt: nowUTC()}, 25)
		if len(want) != 60 || !slices.Equal(got, want) || pages != 3 {
			t.Errorf("%s: paged %d ids in %d pages, unpaged %d; want the 60 holders in 3 pages, the same order", dir, len(got), pages, len(want))
		}
		live, err := refOwner(t).LiveHolderOfMobile(t.Context(), gateSixtyHolders)
		if err != nil {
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
	t.Parallel()
	seedBusyContacts(t, 120)
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	handler := query.NewListUnverifiedContactsHandler(reader, nowUTC)
	byCallback := sortOf(query.SortContactCallbackAt, listquery.Asc)
	want, err := refOwner(t).BusyContactIDsByCallback(t.Context(), ownerseed.BusyContactIDsByCallbackParams{})
	if err != nil {
		t.Fatal(err)
	}
	first, err := handler.Handle(t.Context(), query.ListUnverifiedContactsQuery{Sort: byCallback, Filter: query.ContactFilter{}, PageSize: 50})
	if err != nil || len(first.Items) != 50 || !first.HasMore {
		t.Fatalf("first page = %d items, more %v, %v", len(first.Items), first.HasMore, err)
	}
	last := first.Items[49].ID
	if last != want[49] {
		t.Fatalf("the page ends at %s, want %s", last, want[49])
	}
	// a call is logged on the last row (it is verified, its callback cleared) and another row's callback is moved a day on
	if err := refOwner(t).VerifyContactClearingItsCallback(t.Context(), pgUUID(t, last)); err != nil {
		t.Fatal(err)
	}
	if err := refOwner(t).PostponeContactCallbackADay(t.Context(), pgUUID(t, want[10])); err != nil {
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
	t.Parallel()
	seedMobileHolders(t, gateSixtyHolders, 60)
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	id, err := refOwner(t).LiveHolderOfMobile(t.Context(), gateSixtyHolders)
	if err != nil {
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
