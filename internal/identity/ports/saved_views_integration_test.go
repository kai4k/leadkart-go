//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// W3 lists plan 5, E3: a saved view over HTTP — private and team visibility, the default, the
// creator-or-admin archive and the refusals.
func TestHTTP_Identity_SavedViews(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "savedviews")
	mk := func(name, roleName string) hosttest.CreatedMember {
		m := f.CreateMember(t, owner, name)
		f.AssignRole(t, owner.AccessToken, m.MembershipID, f.RoleIDByName(t, owner.AccessToken, roleName))
		return m
	}
	sales := role.SystemRoles.Tenant
	head, rep, other := mk("head", sales.SalesManager), mk("rep", sales.SalesExecutive), mk("other", sales.SalesExecutive)
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+rep.MembershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: head.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("rep -> head: %d %s", r.Status, r.Body)
	}
	headToken, repToken, otherToken := f.LoginToken(t, head.Email, head.Password), f.LoginToken(t, rep.Email, rep.Password), f.LoginToken(t, other.Email, other.Password)

	const list = "identity.permission_requests"
	document := json.RawMessage(`{"v":1,"layout":"list"}`)
	create := func(token, name, visibility string) string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/saved-views", token,
			ports.CreateSavedViewRequest{ListKey: list, Name: name, Visibility: visibility, Payload: document})
		var c ports.SavedViewCreatedDto
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("create %s: %d %s", name, r.Status, r.Body)
		}
		return c.ID
	}
	team := create(headToken, "Team queue", "team")
	private := create(headToken, "Mine only", "private")

	names := func(token string) []string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/saved-views?list_key="+list, token, nil)
		var page ports.SavedViewListDto
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
			t.Fatalf("list: %d %s", r.Status, r.Body)
		}
		got := []string{}
		for _, v := range page.Items {
			name := v.Name
			if v.IsDefault {
				name += "*"
			}
			got = append(got, name)
		}
		return got
	}
	want := func(who, token string, expected ...string) {
		t.Helper()
		if got := names(token); !slices.Equal(got, append([]string{}, expected...)) {
			t.Errorf("%s sees %v, want %v", who, got, expected)
		}
	}
	want("head", headToken, "Mine only", "Team queue")
	want("rep", repToken, "Team queue")
	want("other", otherToken)

	put := f.AuthedJSON(t, http.MethodPut, "/api/v1/saved-view-defaults", repToken, ports.SetDefaultSavedViewRequest{ListKey: list, ViewID: &team})
	if put.Status != http.StatusOK {
		t.Fatalf("default: %d %s", put.Status, put.Body)
	}
	want("rep", repToken, "Team queue*")

	refused := func(method, path, token string, body any, status int, code string) {
		t.Helper()
		r := f.AuthedJSON(t, method, path, token, body)
		if r.Status != status || !hosttest.JsonHasError(r.Body, code) {
			t.Errorf("%s %s: %d %s, want %d %s", method, path, r.Status, r.Body, status, code)
		}
	}
	rename := "Theirs now"
	refused(http.MethodPatch, "/api/v1/saved-views/"+team, repToken, ports.UpdateSavedViewRequest{Name: &rename}, http.StatusNotFound, "view_not_found")
	refused(http.MethodPost, "/api/v1/saved-views/"+team+"/archivals", repToken, nil, http.StatusNotFound, "view_not_found")
	refused(http.MethodPut, "/api/v1/saved-view-defaults", repToken, ports.SetDefaultSavedViewRequest{ListKey: list, ViewID: &private}, http.StatusNotFound, "view_not_found")
	refused(http.MethodPost, "/api/v1/saved-views", repToken,
		ports.CreateSavedViewRequest{ListKey: list, Name: "Phone", Visibility: "private", Payload: json.RawMessage(`{"v":1,"layout":"list","page":{"phone":"9876543210"}}`)},
		http.StatusUnprocessableEntity, "invalid_payload")
	refused(http.MethodPost, "/api/v1/saved-views", repToken,
		ports.CreateSavedViewRequest{ListKey: list, Name: "Typed", Visibility: "private", Payload: json.RawMessage(`{"v":1,"layout":"list","url":{"search":"9876543210"}}`)},
		http.StatusUnprocessableEntity, "invalid_payload")
	refused(http.MethodGet, "/api/v1/saved-views?list_key=nope", repToken, nil, http.StatusUnprocessableEntity, "unknown_list")

	refused(http.MethodPost, "/api/v1/saved-views", headToken,
		ports.CreateSavedViewRequest{ListKey: list, Name: "team QUEUE", Visibility: "private", Payload: document},
		http.StatusConflict, "view_name_taken")

	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/saved-views/"+team+"/archivals", owner.AccessToken, nil); r.Status != http.StatusNoContent {
		t.Fatalf("admin archive: %d %s", r.Status, r.Body)
	}
	want("rep", repToken)
}

// Each of the four saved-view writes, sent twice under one X-Command-Id, answers the first answer
// again and writes once.
func TestHTTP_Identity_SavedViewWritesReplay(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	tok := f.RegisterAndLogin(t, "savedviewreplay").AccessToken
	const list = "identity.permission_requests"
	document := json.RawMessage(`{"v":1,"layout":"list"}`)

	replayed := func(method, path string, body any, status int) []byte {
		t.Helper()
		headers := map[string]string{"X-Forwarded-For": "198.51.100.78", "X-Command-Id": uuid.NewString()}
		first := f.DoWithHeaders(t, method, path, tok, body, headers)
		again := f.DoWithHeaders(t, method, path, tok, body, headers)
		if first.Status != status || again.Status != status || string(again.Body) != string(first.Body) ||
			again.Header.Get("X-Idempotent-Replay") != "true" {
			t.Fatalf("%s %s: %d %s, then %d %s replay=%q", method, path, first.Status, first.Body,
				again.Status, again.Body, again.Header.Get("X-Idempotent-Replay"))
		}
		return first.Body
	}

	var saved ports.SavedViewCreatedDto
	body := replayed(http.MethodPost, "/api/v1/saved-views",
		ports.CreateSavedViewRequest{ListKey: list, Name: "Retried", Visibility: "private", Payload: document}, http.StatusCreated)
	if err := json.Unmarshal(body, &saved); err != nil {
		t.Fatalf("created: %v", err)
	}
	renamed := "Retried twice"
	replayed(http.MethodPatch, "/api/v1/saved-views/"+saved.ID, ports.UpdateSavedViewRequest{Name: &renamed}, http.StatusNoContent)
	replayed(http.MethodPut, "/api/v1/saved-view-defaults", ports.SetDefaultSavedViewRequest{ListKey: list, ViewID: &saved.ID}, http.StatusOK)

	items := func() []ports.SavedViewDto {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/saved-views?list_key="+list, tok, nil)
		var page ports.SavedViewListDto
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
			t.Fatalf("list: %d %s", r.Status, r.Body)
		}
		return page.Items
	}
	if got := items(); len(got) != 1 || got[0].Name != renamed || !got[0].IsDefault {
		t.Errorf("after the retries: %+v", got)
	}
	replayed(http.MethodPost, "/api/v1/saved-views/"+saved.ID+"/archivals", nil, http.StatusNoContent)
	if got := items(); len(got) != 0 {
		t.Errorf("after the archive: %+v", got)
	}
}
