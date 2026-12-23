//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// C3-2 end to end: GET /users?q= finds members by name, email, designation or department, case-insensitively,
// inside the company, combined with the status filter and the keyset, with the refusals a bad q gets.

package ports_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_Users_DirectorySearch(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "usersearch")
	priya := f.CreateMember(t, owner, "priya") // priya-<token> <generated last name>, priya-<token>@http.test
	amit := f.CreateMember(t, owner, "amit")
	if r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+amit.MembershipID+"/profile", owner.AccessToken,
		ports.UpdateUserProfileRequest{Designation: "Regional Sales Head", Department: "Pharma Distribution", StatusMessage: ""}); r.Status != http.StatusOK {
		t.Fatalf("set designation: %d %s", r.Status, r.Body)
	}

	search := func(q string, extra string) (int, []string, []byte) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users?q="+url.QueryEscape(q)+extra, owner.AccessToken, nil)
		var out ports.ListUsersResponse
		if r.Status == http.StatusOK {
			if err := json.Unmarshal(r.Body, &out); err != nil {
				t.Fatalf("list body: %v %s", err, r.Body)
			}
		}
		ids := []string{}
		for _, u := range out.Users {
			ids = append(ids, u.MembershipID)
		}
		return r.Status, ids, r.Body
	}
	for name, tc := range map[string]struct {
		q    string
		want []string
	}{
		"a first name, any case":     {"PRIYA", []string{priya.MembershipID}},
		"the domain everyone shares": {"@http.test", []string{amit.MembershipID, priya.MembershipID, owner.MembershipID}},
		"part of an email":           {"amit-", []string{amit.MembershipID}},
		"a designation":              {"sales head", []string{amit.MembershipID}},
		"a department":               {"distribution", []string{amit.MembershipID}},
		"nothing matches":            {"zzzz", []string{}},
		"a % is a character, not *":  {"pri%", []string{}},
	} {
		st, got, body := search(tc.q, "")
		if st != http.StatusOK || !sameMembers(got, tc.want) {
			t.Errorf("%s (q=%q): %d %v %s, want %v", name, tc.q, st, got, body, tc.want)
		}
	}
	// the status counts stay the whole company's whatever the search narrows to
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users?q=priya", owner.AccessToken, nil)
	var page ports.ListUsersResponse
	if err := json.Unmarshal(r.Body, &page); err != nil || page.StatusCounts == nil || page.StatusCounts.Active < 3 {
		t.Errorf("status_counts on a search: %+v (%v), want the whole company's (owner + 2 members)", page.StatusCounts, err)
	}
	for q, code := range map[string]string{"a": "search_query_too_short", string(make([]byte, 0)) + longQuery(): "search_query_too_long"} {
		if st, _, body := search(q, ""); st != http.StatusBadRequest || !hosttest.JsonHasError(body, code) {
			t.Errorf("q of %d characters: %d %s, want 400 %s", len(q), st, body, code)
		}
	}
}

func sameMembers(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[string]bool{}
	for _, g := range got {
		seen[g] = true
	}
	for _, w := range want {
		if !seen[w] {
			return false
		}
	}
	return true
}

func longQuery() string {
	b := make([]byte, 101)
	for i := range b {
		b[i] = 'a'
	}
	return string(b)
}
