package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

type fakeContacts struct {
	rows   []query.UnverifiedContactView
	resume *query.ContactResume  // where the read stopped at its scan budget, if it did
	keys   []query.ContactResume // the walk's keys of the rows, when the double answers them
	calls  []query.ContactCall
	seen   query.ContactFilter
}

func (f *fakeContacts) ListContacts(_ context.Context, _ listquery.Sort, flt query.ContactFilter, _ pagination.Cursor, limit int) (query.ContactScan, error) {
	f.seen = flt
	return query.ContactScan{Rows: f.rows[:min(limit, len(f.rows))], Resume: f.resume, Keys: f.keys}, nil
}

func (f *fakeContacts) GetContact(_ context.Context, id unverifiedcontact.ID) (query.ContactDetail, error) {
	for _, r := range f.rows {
		if r.ID == id.String() {
			return query.ContactDetail{UnverifiedContactView: r}, nil
		}
	}
	return query.ContactDetail{}, query.ErrContactNotFound
}

func (f *fakeContacts) ListContactCalls(_ context.Context, _ unverifiedcontact.ID, _ listquery.Sort, _ pagination.Cursor, limit int) ([]query.ContactCall, error) {
	return f.calls[:min(limit, len(f.calls))], nil
}

var contactNow = time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)

func contactRows(n int) []query.UnverifiedContactView {
	out := make([]query.UnverifiedContactView, n)
	for i := range out {
		at := contactNow.Add(time.Duration(i) * time.Minute)
		out[i] = query.UnverifiedContactView{ID: "01900000-0000-7000-8000-00000000010" + string(rune('0'+i)), CreatedAt: at, CallbackAt: &at}
	}
	return out
}

// A page's cursor stands on the value of the sort the page is in: the creation time, or the callback time.
func TestListContacts_CursorStandsOnTheSortValue(t *testing.T) {
	t.Parallel()
	rows := contactRows(4)
	later := rows[3].CreatedAt.Add(time.Hour)
	rows[1].CallbackAt = &later
	h := query.NewListUnverifiedContactsHandler(&fakeContacts{rows: rows}, func() time.Time { return contactNow })

	byCreated := listquery.Sort{Key: query.SortContactCreatedAt, Dir: listquery.Asc}
	page, err := h.Handle(t.Context(), query.ListUnverifiedContactsQuery{Sort: byCreated, PageSize: 2})
	if err != nil || len(page.Items) != 2 || !page.HasMore {
		t.Fatalf("page = %d items, more=%v, err=%v; want 2 and more", len(page.Items), page.HasMore, err)
	}
	c, err := pagination.DecodeFor(page.NextCursor, pagination.BindPlatform(pagination.ListPlatformUnverifiedContacts), byCreated.String(), pagination.ValueTime)
	if err != nil || !c.SortValue.Equal(rows[1].CreatedAt) {
		t.Errorf("cursor = %v, %v; want the second row's creation time", c.SortValue, err)
	}

	byCallback := listquery.Sort{Key: query.SortContactCallbackAt, Dir: listquery.Asc}
	page, err = h.Handle(t.Context(), query.ListUnverifiedContactsQuery{Sort: byCallback, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	c, err = pagination.DecodeFor(page.NextCursor, pagination.BindPlatform(pagination.ListPlatformUnverifiedContacts), byCallback.String(), pagination.ValueTime)
	if err != nil || !c.SortValue.Equal(later) {
		t.Errorf("callback cursor = %v, %v; want the second row's callback time", c.SortValue, err)
	}
}

// "Callback due" is judged at the handler's clock, not the caller's.
func TestListContacts_CallbackDueIsJudgedAtTheHandlersClock(t *testing.T) {
	t.Parallel()
	f := &fakeContacts{rows: contactRows(1)}
	h := query.NewListUnverifiedContactsHandler(f, func() time.Time { return contactNow })
	if _, err := h.Handle(t.Context(), query.ListUnverifiedContactsQuery{Sort: listquery.Sort{Key: query.SortContactCreatedAt, Dir: listquery.Asc}, Filter: query.ContactFilter{CallbackDue: true}}); err != nil {
		t.Fatal(err)
	}
	if !f.seen.CallbackDue || !f.seen.NowAt.Equal(contactNow) {
		t.Errorf("filter = %+v, want callback_due judged at %v", f.seen, contactNow)
	}
}

func TestGetContactDetail_AnswersOrNotFound(t *testing.T) {
	t.Parallel()
	rows := contactRows(1)
	h := query.NewGetContactDetailHandler(&fakeContacts{rows: rows})
	if d, err := h.Handle(t.Context(), unverifiedcontact.ID(rows[0].ID)); err != nil || d.ID != rows[0].ID {
		t.Fatalf("detail = %v, %v", d.ID, err)
	}
	if _, err := h.Handle(t.Context(), "01900000-0000-7000-8000-0000000000ff"); !errors.Is(err, query.ErrContactNotFound) {
		t.Errorf("unknown contact = %v, want ErrContactNotFound", err)
	}
}

func TestListContactCalls_CursorStandsOnLoggedAt(t *testing.T) {
	t.Parallel()
	calls := []query.ContactCall{{ID: "01900000-0000-7000-8000-000000000201", LoggedAt: contactNow}, {ID: "01900000-0000-7000-8000-000000000202", LoggedAt: contactNow.Add(-time.Hour)}, {ID: "01900000-0000-7000-8000-000000000203", LoggedAt: contactNow.Add(-2 * time.Hour)}}
	h := query.NewListContactCallsHandler(&fakeContacts{calls: calls})
	sort := listquery.Sort{Key: query.SortCallLoggedAt, Dir: listquery.Desc}
	page, err := h.Handle(t.Context(), query.ListContactCallsQuery{Sort: sort, PageSize: 2})
	if err != nil || len(page.Items) != 2 || !page.HasMore {
		t.Fatalf("page = %d, more=%v, err=%v", len(page.Items), page.HasMore, err)
	}
	c, err := pagination.DecodeFor(page.NextCursor, pagination.BindPlatform(pagination.ListPlatformContactCalls), sort.String(), pagination.ValueTime)
	if err != nil || !c.SortValue.Equal(calls[1].LoggedAt) {
		t.Errorf("cursor = %v, %v; want the second call's time", c.SortValue, err)
	}
}

// A read that spent its scan budget before the page filled answers the short, even empty, page with more=true and a cursor on the last
// key it scanned (not on a returned row); a read that filled the page ignores the resume key and stands on the page's last row.
func TestListContacts_AShortPageResumesAfterTheLastKeyScanned(t *testing.T) {
	t.Parallel()
	byCreated := listquery.Sort{Key: query.SortContactCreatedAt, Dir: listquery.Asc}
	scanned := query.ContactResume{At: contactNow.Add(time.Hour), ID: "01900000-0000-7000-8000-0000000000aa"}
	for name, c := range map[string]struct {
		rows      int
		resume    *query.ContactResume
		wantItems int
		wantMore  bool
		wantAt    time.Time
		wantID    string
	}{
		"an empty page":              {0, &scanned, 0, true, scanned.At, scanned.ID},
		"a short page":               {1, &scanned, 1, true, scanned.At, scanned.ID},
		"the end of the list":        {1, nil, 1, false, time.Time{}, ""},
		"a full page ignores resume": {3, &scanned, 2, true, contactRows(3)[1].CreatedAt, contactRows(3)[1].ID},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := query.NewListUnverifiedContactsHandler(&fakeContacts{rows: contactRows(c.rows), resume: c.resume}, func() time.Time { return contactNow })
			page, err := h.Handle(t.Context(), query.ListUnverifiedContactsQuery{Sort: byCreated, PageSize: 2})
			if err != nil || len(page.Items) != c.wantItems || page.HasMore != c.wantMore {
				t.Fatalf("page = %d items, more=%v, err=%v; want %d, more=%v", len(page.Items), page.HasMore, err, c.wantItems, c.wantMore)
			}
			if !c.wantMore {
				return
			}
			cur, err := pagination.DecodeFor(page.NextCursor, pagination.BindPlatform(pagination.ListPlatformUnverifiedContacts), byCreated.String(), pagination.ValueTime)
			if err != nil || !cur.SortValue.Equal(c.wantAt) || cur.ID != c.wantID {
				t.Errorf("cursor = %v %q, %v; want %v %q", cur.SortValue, cur.ID, err, c.wantAt, c.wantID)
			}
		})
	}
}

// A row's cursor is the key the walk answered for it, not the key of the row as read afterwards: the callback of the last row was cleared
// between the walk and the read, and the row alone would put its cursor on its creation time.
func TestListContacts_CursorStandsOnTheWalkKeyNotTheReReadRow(t *testing.T) {
	t.Parallel()
	rows := contactRows(3)
	walked := rows[1].CreatedAt.Add(24 * time.Hour)
	keys := []query.ContactResume{{At: rows[0].CreatedAt, ID: rows[0].ID}, {At: walked, ID: rows[1].ID}, {At: walked.Add(time.Hour), ID: rows[2].ID}}
	rows[1].CallbackAt = nil // cleared since the walk
	byCallback := listquery.Sort{Key: query.SortContactCallbackAt, Dir: listquery.Asc}
	h := query.NewListUnverifiedContactsHandler(&fakeContacts{rows: rows, keys: keys}, func() time.Time { return contactNow })
	page, err := h.Handle(t.Context(), query.ListUnverifiedContactsQuery{Sort: byCallback, PageSize: 2})
	if err != nil || !page.HasMore {
		t.Fatalf("page = %+v, %v", page, err)
	}
	cur, err := pagination.DecodeFor(page.NextCursor, pagination.BindPlatform(pagination.ListPlatformUnverifiedContacts), byCallback.String(), pagination.ValueTime)
	if err != nil || !cur.SortValue.Equal(walked) || cur.ID != rows[1].ID {
		t.Errorf("cursor = %v %q, %v; want the walk's key %v %q", cur.SortValue, cur.ID, err, walked, rows[1].ID)
	}
}
