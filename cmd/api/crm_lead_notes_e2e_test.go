//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// Notes on a lead on the wired stack: a note is written (201 {id}, the same X-Command-Id replays that answer and
// writes no second note), listed newest first naming its author, accepted on a converted lead, refused when blank or
// over 2000 characters, hidden (404, as a lead that does not exist) from a rep whose scope does not hold the lead,
// and there is no route that edits or removes one.
func TestE2E_LeadNotes_WriteListReplayScopeAndNoEditOrDelete(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		return wireCrm(depsOf(pool, time.Now)), wireOrders(depsOf(pool, nil)), nil
	})
	owner := f.registerAndLogin(t, "leadnotes")
	rep := f.createMember(t, owner, "notesrep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.loginToken(t, rep.email, rep.password)

	lead := f.seedCrmLead(t, owner.TenantID, rep.membershipID, "new")
	converted := f.seedCrmLead(t, owner.TenantID, owner.MembershipID, "converted")
	elsewhere := f.seedCrmLead(t, owner.TenantID, owner.MembershipID, "new") // not the rep's
	send := func(method, path, tok string, body any, cmd string) httpResp {
		t.Helper()
		h := map[string]string{"X-Forwarded-For": "198.51.100.91"}
		if cmd != "" {
			h["X-Command-Id"] = cmd
		}
		return f.doWithHeaders(t, method, path, tok, body, h)
	}
	notesOf := func(leadID, tok string) (items []struct {
		ID, Body, CreatedBy string
	}, status int) {
		t.Helper()
		r := send(http.MethodGet, "/api/v1/crm/leads/"+leadID+"/notes", tok, nil, "")
		var page struct {
			Items []struct {
				ID        string `json:"id"`
				Body      string `json:"body"`
				CreatedBy string `json:"created_by_membership_id"`
			} `json:"items"`
		}
		if r.status == http.StatusOK && json.Unmarshal(r.body, &page) != nil {
			t.Fatalf("notes page: %s", r.body)
		}
		for _, it := range page.Items {
			items = append(items, struct{ ID, Body, CreatedBy string }{it.ID, it.Body, it.CreatedBy})
		}
		return items, r.status
	}
	path := "/api/v1/crm/leads/" + lead + "/notes"

	cmd := uuid.NewString()
	first := send(http.MethodPost, path, repTok, map[string]any{"body": "  asked for the price list  "}, cmd)
	var created struct {
		ID string `json:"id"`
	}
	if first.status != http.StatusCreated || json.Unmarshal(first.body, &created) != nil || created.ID == "" {
		t.Fatalf("write = %d %s, want 201 {id}", first.status, first.body)
	}
	if again := send(http.MethodPost, path, repTok, map[string]any{"body": "  asked for the price list  "}, cmd); again.status != http.StatusCreated ||
		again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(first.body) {
		t.Fatalf("replay = %d replay=%q %s, want the first answer", again.status, again.header.Get("X-Idempotent-Replay"), again.body)
	}
	if r := send(http.MethodPost, path, repTok, map[string]any{"body": "second thought"}, uuid.NewString()); r.status != http.StatusCreated {
		t.Fatalf("second note = %d %s", r.status, r.body)
	}
	got, status := notesOf(lead, repTok)
	if status != http.StatusOK || len(got) != 2 || got[0].Body != "second thought" || got[1].Body != "asked for the price list" || got[1].ID != created.ID || got[1].CreatedBy != rep.membershipID {
		t.Fatalf("notes = %d %+v, want two, newest first, the replay having written none, trimmed, by the rep", status, got)
	}

	// a lost or converted lead takes a note
	if r := send(http.MethodPost, "/api/v1/crm/leads/"+converted+"/notes", owner.AccessToken, map[string]any{"body": "after the sale"}, uuid.NewString()); r.status != http.StatusCreated {
		t.Fatalf("a converted lead = %d %s, want 201", r.status, r.body)
	}

	// refusals
	for name, c := range map[string]struct {
		path string
		body any
		want int
		code string
	}{
		"blank body":      {path, map[string]any{"body": "   "}, http.StatusUnprocessableEntity, "validation_failed"},
		"missing body":    {path, map[string]any{}, http.StatusUnprocessableEntity, "validation_failed"},
		"body of 2001":    {path, map[string]any{"body": strings.Repeat("a", 2001)}, http.StatusUnprocessableEntity, "body_too_long"},
		"unknown lead":    {"/api/v1/crm/leads/" + uuid.NewString() + "/notes", map[string]any{"body": "x"}, http.StatusNotFound, "lead_not_found"},
		"a bad lead id":   {"/api/v1/crm/leads/not-a-uuid/notes", map[string]any{"body": "x"}, http.StatusBadRequest, ""},
		"not JSON":        {path, "{", http.StatusBadRequest, ""},
		"a lead not mine": {"/api/v1/crm/leads/" + elsewhere + "/notes", map[string]any{"body": "x"}, http.StatusNotFound, "lead_not_found"},
	} {
		r := send(http.MethodPost, c.path, repTok, c.body, uuid.NewString())
		if r.status != c.want || (c.code != "" && errCodeOf(r) != c.code) {
			t.Errorf("%s: %d %s, want %d %s", name, r.status, r.body, c.want, c.code)
		}
	}
	if _, st := notesOf(elsewhere, repTok); st != http.StatusNotFound {
		t.Errorf("reading the notes of a lead outside the scope = %d, want 404", st)
	}
	if n, st := notesOf(elsewhere, owner.AccessToken); st != http.StatusOK || len(n) != 0 {
		t.Errorf("the owner reads that lead's notes = %d %v, want an empty page", st, n)
	}

	// no route edits or removes a note: whatever the verb, the note stays
	for _, c := range []struct{ method, path string }{
		{http.MethodPut, path}, {http.MethodPatch, path}, {http.MethodDelete, path},
		{http.MethodPut, path + "/" + created.ID}, {http.MethodPatch, path + "/" + created.ID}, {http.MethodDelete, path + "/" + created.ID},
	} {
		if r := send(c.method, c.path, repTok, map[string]any{"body": "edited"}, uuid.NewString()); r.status < 400 {
			t.Errorf("%s %s = %d %s: a note is never edited or removed", c.method, c.path, r.status, r.body)
		}
	}
	if after, _ := notesOf(lead, repTok); len(after) != 2 || after[1].Body != "asked for the price list" {
		t.Fatalf("notes after the attempts = %+v, want the same two, unedited", after)
	}
}
