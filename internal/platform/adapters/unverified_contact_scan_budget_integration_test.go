//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.
// arch-test:raw-sql-justified — seeds a few thousand contacts in one statement as the schema owner, so the scan budget is spent by
//   real index rows; the repository writes one contact at a time.

package adapters_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
)

// seedBudgetContacts writes n contacts as the schema owner, one minute apart from 2026-06-01, named "Plain Contact" except the ones at
// the positions in rare, named "Rare Pharma". Position g has mobile +9166 + g.
func seedBudgetContacts(t *testing.T, n int, rare []int) {
	t.Helper()
	sharedPG.TruncateAll(t)
	if _, err := ownerConn(t).Exec(t.Context(), `INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
			has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
		SELECT gen_random_uuid(), 'verified', CASE WHEN g = ANY($2::int[]) THEN 'Rare Pharma' ELSE 'Plain Contact' END,
		       '+9166' || lpad(g::text, 8, '0'), '411001', 'Pune', 'Pune', 'Maharashtra', true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days',
		       timestamptz '2026-06-01' + (g || ' minutes')::interval, gen_random_uuid()
		FROM generate_series(1, $1::int) g`, n, rare); err != nil {
		t.Fatalf("seed the contacts: %v", err)
	}
	sharedPG.Analyze(t, "platform.unverified_contacts")
}

// A read that spends its scan budget before the page fills answers the rows it found, even none, and resumes after the last key it
// SCANNED: walked page by page, every match comes once and none is skipped, in both created_at orders.
func TestContactList_ABudgetSpentBeforeThePageFillsResumesAfterTheLastKeyScanned(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	const total = 2300
	rare := []int{1150, 1250} // none in the first thousand rows scanned from either end, both in the second
	seedBudgetContacts(t, total, rare)
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	now := nowUTC()
	for name, dir := range map[string]listquery.Dir{"oldest first": listquery.Asc, "newest first": listquery.Desc} {
		// arch-test:serial — the cases share the one seeded table the parent owns
		t.Run(name, func(t *testing.T) {
			sort := listquery.Sort{Key: query.SortContactCreatedAt, Dir: dir}
			var cursor pagination.Cursor
			var found []string
			var sizes []int
			for pageNo := range 10 {
				scan, err := reader.ListContacts(t.Context(), sort, query.ContactFilter{QName: "rare", NowAt: now}, cursor, 51)
				if err != nil {
					t.Fatalf("page %d: %v", pageNo, err)
				}
				for _, v := range scan.Rows {
					found = append(found, v.ContactName)
				}
				sizes = append(sizes, len(scan.Rows))
				if scan.Resume == nil {
					break
				}
				if pageNo == 0 && len(scan.Rows) != 0 {
					t.Fatalf("the first page found %d rows within a thousand scanned, want none (an empty page with a resume key)", len(scan.Rows))
				}
				cursor = pagination.Cursor{Key: sort.String(), SortValue: scan.Resume.At, ID: scan.Resume.ID}
			}
			if !slices.Equal(found, []string{"Rare Pharma", "Rare Pharma"}) {
				t.Fatalf("the walk found %v over pages of %v, want both matches once", found, sizes)
			}
			if len(sizes) != 3 {
				t.Errorf("the walk took %d pages (%v), want 3: 1,000 scanned each, the last short of the budget", len(sizes), sizes)
			}
		})
	}
}

// The resume key is the last row scanned, not the last row returned: a page that found a match early still resumes at the end of its
// thousand, so the next page does not read the same rows again.
func TestContactList_TheResumeKeyIsTheLastRowScannedNotTheLastReturned(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	seedBudgetContacts(t, 1500, []int{10})
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	sort := listquery.Sort{Key: query.SortContactCreatedAt, Dir: listquery.Asc}
	scan, err := reader.ListContacts(t.Context(), sort, query.ContactFilter{QName: "rare", NowAt: nowUTC()}, pagination.Cursor{}, 51)
	if err != nil || len(scan.Rows) != 1 || scan.Resume == nil {
		t.Fatalf("first read = %d rows, resume %v, %v; want the one match and a resume key", len(scan.Rows), scan.Resume, err)
	}
	var thousandth string
	if err := ownerConn(t).QueryRow(t.Context(), `SELECT id::text FROM platform.unverified_contacts ORDER BY created_at, id OFFSET 999 LIMIT 1`).Scan(&thousandth); err != nil {
		t.Fatal(err)
	}
	if scan.Resume.ID != thousandth {
		t.Errorf("resume key %s is not the thousandth row scanned (%s)", scan.Resume.ID, thousandth)
	}
}

// A number is answered by a lookup of its holders: the live contact and the closed twins before it, in the sort's order, with the
// other filters applied; a number nobody holds is an empty page that ends the list.
func TestContactList_AMobileIsALookupOfItsHolders(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	seedBudgetContacts(t, 1500, nil)
	owner := ownerConn(t)
	if _, err := owner.Exec(t.Context(), `UPDATE platform.unverified_contacts SET mobile_e164 = '+919000000001', state = 'rejected' WHERE mobile_e164 = '+916600000100'`); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(t.Context(), `UPDATE platform.unverified_contacts SET mobile_e164 = '+919000000001' WHERE mobile_e164 = '+916600001400'`); err != nil {
		t.Fatal(err)
	}
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	sort := listquery.Sort{Key: query.SortContactCreatedAt, Dir: listquery.Asc}
	list := func(f query.ContactFilter, cursor pagination.Cursor, size int) query.ContactScan {
		t.Helper()
		f.NowAt, f.QMobile = nowUTC(), "+919000000001"
		scan, err := reader.ListContacts(t.Context(), sort, f, cursor, size)
		if err != nil {
			t.Fatal(err)
		}
		return scan
	}
	both := list(query.ContactFilter{}, pagination.Cursor{}, 10)
	if len(both.Rows) != 2 || both.Resume != nil || !both.Rows[0].CreatedAt.Before(both.Rows[1].CreatedAt) {
		t.Fatalf("the holders = %+v, want the two in created order and no resume key", both)
	}
	if live := list(query.ContactFilter{States: []string{"verified"}}, pagination.Cursor{}, 10); len(live.Rows) != 1 || live.Rows[0].ID != both.Rows[1].ID {
		t.Errorf("the live holder = %+v, want the verified one only", live.Rows)
	}
	next := list(query.ContactFilter{}, pagination.Cursor{Key: sort.String(), SortValue: both.Rows[0].CreatedAt, ID: both.Rows[0].ID}, 10)
	if len(next.Rows) != 1 || next.Rows[0].ID != both.Rows[1].ID {
		t.Errorf("after the first holder = %+v, want the second", next.Rows)
	}
	nobody := query.ContactFilter{QMobile: "+919000000002", NowAt: nowUTC()}
	if got, err := reader.ListContacts(t.Context(), sort, nobody, pagination.Cursor{}, 10); err != nil || len(got.Rows) != 0 || got.Resume != nil {
		t.Errorf("a number nobody holds = %+v, %v; want an empty page that ends the list", got, err)
	}
}
