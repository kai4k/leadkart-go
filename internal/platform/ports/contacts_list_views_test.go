package ports_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
)

// contactLister records the read it was asked and answers a scan that stopped at its budget on a given key.
type contactLister struct {
	sort   listquery.Sort
	filter query.ContactFilter
	cursor pagination.Cursor
	resume *query.ContactResume
}

func (l *contactLister) ListContacts(_ context.Context, s listquery.Sort, f query.ContactFilter, c pagination.Cursor, _ int) (query.ContactScan, error) {
	l.sort, l.filter, l.cursor = s, f, c
	return query.ContactScan{Resume: l.resume}, nil
}

func listContacts(t *testing.T, lister *contactLister, q url.Values) (code int, body map[string]any) {
	t.Helper()
	sealPlatformSpecs(t)
	a, _, _ := buildApp(t)
	a.Queries.ListUnverifiedContacts = query.NewListUnverifiedContactsHandler(lister, func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) })
	mux := wireMux(t, platformClaims([]string{permission.IdentityPermissions.PlatformUnverifiedContacts.Manage}), a)
	rec := doRequest(t, mux, "GET", "/api/v1/platform/unverified-contacts?"+q.Encode(), nil)
	body = map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("answer %q is not JSON: %v", rec.Body.String(), err)
	}
	return rec.Code, body
}

// What `q` is decides the sorts a list offers: a name is searched and answered in name order (the default of that view, and the only
// one), a mobile number lists its holders in the created order, and the queue (no search) has the created and callback orders.
func TestListUnverifiedContacts_TheSearchDecidesTheOfferedSorts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, q, sort string
		wantCode      int
		wantSort      string
		wantProblem   string
	}{
		{"the queue defaults to created_at:asc", "", "", http.StatusOK, "created_at:asc", ""},
		{"the queue offers the callback order", "", "callback_at:asc", http.StatusOK, "callback_at:asc", ""},
		{"a name is answered in name order by default", "anil", "", http.StatusOK, "contact_name:asc", ""},
		{"a name may name its order", "anil", "contact_name:asc", http.StatusOK, "contact_name:asc", ""},
		{"a name with the key alone", "anil", "contact_name", http.StatusOK, "contact_name:asc", ""},
		{"a name is not searched in created order", "anil", "created_at:asc", http.StatusBadRequest, "", listquery.CodeSortNotOffered},
		{"a name is not searched in callback order", "anil", "callback_at:asc", http.StatusBadRequest, "", listquery.CodeSortNotOffered},
		{"the queue is not in name order", "", "contact_name:asc", http.StatusBadRequest, "", listquery.CodeSortNotOffered},
		{"a number lists its holders newest first", "9876543210", "created_at:desc", http.StatusOK, "created_at:desc", ""},
		{"a number defaults to created_at:asc", "9876543210", "", http.StatusOK, "created_at:asc", ""},
		{"a number is not in callback order", "9876543210", "callback_at:asc", http.StatusBadRequest, "", listquery.CodeSortNotOffered},
		{"the callback queue of the busy state", "", "callback_at:asc", http.StatusOK, "callback_at:asc", ""},
		{"a number is not in name order", "9876543210", "contact_name:asc", http.StatusBadRequest, "", listquery.CodeSortNotOffered},
		{"an unknown sort stays invalid_sort", "anil", "price:asc", http.StatusBadRequest, "", listquery.CodeInvalidSort},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lister := &contactLister{}
			q := url.Values{}
			if tc.q != "" {
				q.Set("q", tc.q)
			}
			if tc.sort != "" {
				q.Set("sort", tc.sort)
			}
			code, body := listContacts(t, lister, q)
			if code != tc.wantCode {
				t.Fatalf("status %d (%v), want %d", code, body, tc.wantCode)
			}
			if tc.wantProblem != "" {
				if body["error"] != tc.wantProblem {
					t.Fatalf("problem %v, want code %s", body, tc.wantProblem)
				}
				return
			}
			if got := lister.sort.String(); got != tc.wantSort || body["sort"] != tc.wantSort {
				t.Errorf("read in %s, answered sort %v, want %s", got, body["sort"], tc.wantSort)
			}
		})
	}
}

// A name search that stopped at its budget answers a cursor that carries the name key it stood at, and takes it back: the cursor of the name
// order is a text cursor; a created_at cursor is not one (invalid_cursor).
func TestListUnverifiedContacts_TheNameOrderCursorCarriesTheNameKey(t *testing.T) {
	t.Parallel()
	id := "01900000-0000-7000-8000-000000000001"
	lister := &contactLister{resume: &query.ContactResume{Text: "anil pharma", ID: id}}
	code, body := listContacts(t, lister, url.Values{"q": {"anil"}})
	if code != http.StatusOK || body["has_more"] != true {
		t.Fatalf("status %d body %v, want 200 with has_more (a short page that resumes)", code, body)
	}
	token, _ := body["next_cursor"].(string)
	got, err := pagination.DecodeFor(token, pagination.BindPlatform(pagination.ListPlatformUnverifiedContacts), "contact_name:asc", pagination.ValueText)
	if err != nil || got.Text == nil || *got.Text != "anil pharma" || got.ID != id {
		t.Fatalf("next_cursor decodes to %+v, %v; want the name key and the id", got, err)
	}

	again := &contactLister{}
	if code, body = listContacts(t, again, url.Values{"q": {"anil"}, "cursor": {token}}); code != http.StatusOK {
		t.Fatalf("resume with its own cursor: %d %v", code, body)
	}
	if again.cursor.Text == nil || *again.cursor.Text != "anil pharma" || again.cursor.ID != id {
		t.Errorf("the reader was handed %+v, want the cursor the page issued", again.cursor)
	}

	other, err := pagination.Encode(pagination.Cursor{Key: "created_at:asc", SortValue: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ID: id}, pagination.BindPlatform(pagination.ListPlatformUnverifiedContacts))
	if err != nil {
		t.Fatal(err)
	}
	if code, body = listContacts(t, &contactLister{}, url.Values{"q": {"anil"}, "cursor": {other}}); code != http.StatusBadRequest || body["error"] != "invalid_cursor" {
		t.Errorf("a created_at cursor on a name search: %d %v, want 400 invalid_cursor", code, body)
	}
}

// The callback queue lists the busy contacts: asking for it among states that leave busy out is a sort the view does not offer, not an
// empty page; with busy among them it is read.
func TestListUnverifiedContacts_TheCallbackQueueNeedsTheBusyState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		states   []string
		wantCode int
	}{
		{"states without busy", []string{"new", "verified"}, http.StatusBadRequest},
		{"busy alone", []string{"busy"}, http.StatusOK},
		{"busy among others", []string{"new", "busy"}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q := url.Values{"sort": {"callback_at:asc"}, "state": tc.states}
			code, body := listContacts(t, &contactLister{}, q)
			if code != tc.wantCode {
				t.Fatalf("status %d (%v), want %d", code, body, tc.wantCode)
			}
			if code == http.StatusBadRequest && body["error"] != listquery.CodeSortNotOffered {
				t.Errorf("problem %v, want %s", body, listquery.CodeSortNotOffered)
			}
			if code == http.StatusOK && body["view"] != "browse" {
				t.Errorf("view %v, want browse", body["view"])
			}
		})
	}
}
