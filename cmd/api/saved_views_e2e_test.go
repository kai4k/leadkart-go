//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// W3 lists plan 5, E3: a saved view over HTTP — private and team visibility, the default, the
// creator-or-admin archive and the refusals.
func TestE2E_Identity_SavedViews(t *testing.T) {
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "savedviews")
	mk := func(name, roleName string) createdMember {
		m := f.createMember(t, owner, name)
		f.assignRole(t, owner.AccessToken, m.membershipID, f.roleIDByName(t, owner.AccessToken, roleName))
		return m
	}
	sales := role.SystemRoles.Tenant
	head, rep, other := mk("head", sales.SalesManager), mk("rep", sales.SalesExecutive), mk("other", sales.SalesExecutive)
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+rep.membershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: head.membershipID}); r.status != http.StatusOK {
		t.Fatalf("rep -> head: %d %s", r.status, r.body)
	}
	headToken, repToken, otherToken := f.loginToken(t, head.email, head.password), f.loginToken(t, rep.email, rep.password), f.loginToken(t, other.email, other.password)

	const list = "identity.permission_requests"
	document := json.RawMessage(`{"v":1,"layout":"list"}`)
	create := func(token, name, visibility string) string {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, "/api/v1/saved-views", token,
			ports.CreateSavedViewRequest{ListKey: list, Name: name, Visibility: visibility, Payload: document})
		var c ports.SavedViewCreatedDto
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create %s: %d %s", name, r.status, r.body)
		}
		return c.ID
	}
	team := create(headToken, "Team queue", "team")
	private := create(headToken, "Mine only", "private")

	names := func(token string) []string {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/saved-views?list_key="+list, token, nil)
		var page ports.SavedViewListDto
		if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil {
			t.Fatalf("list: %d %s", r.status, r.body)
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

	put := f.authedJSON(t, http.MethodPut, "/api/v1/saved-view-defaults", repToken, ports.SetDefaultSavedViewRequest{ListKey: list, ViewID: &team})
	if put.status != http.StatusOK {
		t.Fatalf("default: %d %s", put.status, put.body)
	}
	want("rep", repToken, "Team queue*")

	refused := func(method, path, token string, body any, status int, code string) {
		t.Helper()
		r := f.authedJSON(t, method, path, token, body)
		if r.status != status || !jsonHasError(r.body, code) {
			t.Errorf("%s %s: %d %s, want %d %s", method, path, r.status, r.body, status, code)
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

	if r := f.authedJSON(t, http.MethodPost, "/api/v1/saved-views/"+team+"/archivals", owner.AccessToken, nil); r.status != http.StatusNoContent {
		t.Fatalf("admin archive: %d %s", r.status, r.body)
	}
	want("rep", repToken)
}
