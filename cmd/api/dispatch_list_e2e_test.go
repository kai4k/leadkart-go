//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// C-3 end to end: the list of consignment notes (the by-order lookup's path without order_id), newest
// first, keyset-paged, narrowed by status, with the refusals a bad filter gets.

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
)

func TestE2E_Dispatch_ListConsignmentNotes(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "dispatchlist")
	tok := owner.AccessToken

	create := func(tag string) string {
		t.Helper()
		orderID := invoicedOrderID(t, f, tok, tag)
		r := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
			OrderID: orderID, CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 1000,
		})
		var c dispatchports.CreateConsignmentNoteResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create note: %d %s", r.status, r.body)
		}
		return c.ConsignmentNoteID
	}
	older, newer := create("LIST-A"), create("LIST-B")
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes/"+older+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: "DK-1"}); r.status != http.StatusOK {
		t.Fatalf("dispatch: %d %s", r.status, r.body)
	}
	waitFor(t, "the saga dispatches the note", func() bool {
		var n dispatchports.ConsignmentNoteDto
		return json.Unmarshal(f.authedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes/"+older, tok, nil).body, &n) == nil && n.Status == "dispatched"
	})

	list := func(query string) (int, dispatchports.ListConsignmentNotesResponse, []byte) {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes"+query, tok, nil)
		var out dispatchports.ListConsignmentNotesResponse
		if r.status == http.StatusOK {
			if err := json.Unmarshal(r.body, &out); err != nil {
				t.Fatalf("list body: %v %s", err, r.body)
			}
		}
		return r.status, out, r.body
	}
	st, all, body := list("")
	if st != http.StatusOK || len(all.Items) != 2 || all.Items[0].ID != newer || all.Items[1].ID != older || all.HasMore {
		t.Fatalf("list: %d %s, want both notes newest first", st, body)
	}
	st, first, body := list("?page_size=1")
	if st != http.StatusOK || len(first.Items) != 1 || first.Items[0].ID != newer || !first.HasMore || first.NextCursor == "" {
		t.Fatalf("first page: %d %s", st, body)
	}
	st, second, body := list("?page_size=1&cursor=" + first.NextCursor)
	if st != http.StatusOK || len(second.Items) != 1 || second.Items[0].ID != older || second.HasMore {
		t.Fatalf("second page: %d %s", st, body)
	}
	st, dispatched, body := list("?status=dispatched")
	if st != http.StatusOK || len(dispatched.Items) != 1 || dispatched.Items[0].ID != older {
		t.Fatalf("status=dispatched: %d %s", st, body)
	}
	for q, code := range map[string]string{"?status=lost": "invalid_status_filter", "?cursor=!!": "invalid_cursor", "?page_size=0": "invalid_page_size"} {
		if st, _, body := list(q); st != http.StatusBadRequest || !jsonHasError(body, code) {
			t.Errorf("%s: %d %s, want 400 %s", q, st, body, code)
		}
	}
}

func jsonHasError(body []byte, code string) bool {
	var e struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(body, &e) == nil && e.Error == code
}

// W3: the list by dispatched and by expected delivery, the notes without the date last, paged across them.
func TestE2E_Dispatch_ViewSorts(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "dispatchsorts")
	tok := owner.AccessToken

	create := func(tag string, expected *time.Time) string {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
			OrderID: invoicedOrderID(t, f, tok, tag), CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 1000, ExpectedDeliveryAt: expected,
		})
		var c dispatchports.CreateConsignmentNoteResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create note: %d %s", r.status, r.body)
		}
		return c.ConsignmentNoteID
	}
	in := func(days int) *time.Time { at := time.Now().UTC().AddDate(0, 0, days); return &at }
	later, unsent, soon := create("SORT-A", in(9)), create("SORT-B", nil), create("SORT-C", in(2))
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes/"+later+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: "DK-9"}); r.status != http.StatusOK {
		t.Fatalf("dispatch: %d %s", r.status, r.body)
	}
	waitFor(t, "the saga dispatches the note", func() bool {
		var n dispatchports.ConsignmentNoteDto
		return json.Unmarshal(f.authedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes/"+later, tok, nil).body, &n) == nil && n.Status == "dispatched"
	})

	for sort, want := range map[string][]string{
		"dispatched:desc":       {later, soon, unsent},
		"expected_delivery:asc": {soon, later, unsent},
	} {
		got, cursor := []string{}, ""
		for range 5 {
			r := f.authedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes?page_size=1&sort="+sort+cursor, tok, nil)
			var page dispatchports.ListConsignmentNotesResponse
			if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil || page.Sort != sort {
				t.Fatalf("%s: %d %s", sort, r.status, r.body)
			}
			for _, n := range page.Items {
				got = append(got, n.ID)
			}
			if !page.HasMore {
				break
			}
			cursor = "&cursor=" + page.NextCursor
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", sort, got, want)
		}
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes?sort=dispatched:asc", tok, nil); r.status != http.StatusBadRequest || !jsonHasError(r.body, "invalid_sort") {
		t.Errorf("dispatched:asc: %d %s, want 400 invalid_sort", r.status, r.body)
	}
}
