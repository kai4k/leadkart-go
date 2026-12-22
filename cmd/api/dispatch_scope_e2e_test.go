//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 N-9, W3, W11: a consignment note follows its order's lead scope (the caller's
// orders scope; no second set of scope permissions), and the dispatch function holds the
// all scope on orders. Outside the scope a note is as one that does not exist.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

func TestE2E_ConsignmentNotes_FollowTheOrderLeadScope(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "cnscope")
	d := permission.IdentityPermissions.Dispatch.ConsignmentNotes
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	// the permission by override, with the sales (own) orders scope: sees only notes of their own orders
	f.grantOverrides(t, owner.AccessToken, rep.membershipID, []string{d.Read, d.Manage}, nil)
	repTok := f.loginToken(t, rep.email, rep.password)
	mineLead := f.seedLeadAssignedTo(t, owner.TenantID, rep.membershipID)
	otherLead := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, mineOrder := f.quoteAndOrder(t, owner.AccessToken, mineLead)
	_, otherOrder := f.quoteAndOrder(t, owner.AccessToken, otherLead)
	note := func(orderID string) string {
		r := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", owner.AccessToken,
			dispatchports.CreateConsignmentNoteRequest{OrderID: orderID, CarrierName: "c", BoxCount: 1, WeightGrams: 1})
		var c dispatchports.CreateConsignmentNoteResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("owner create note: %d %s", r.status, r.body)
		}
		return c.ConsignmentNoteID
	}
	mineNote, otherNote := note(mineOrder), note(otherOrder)
	base := "/api/v1/dispatch/consignment-notes"

	// reads
	if r := f.authedJSON(t, http.MethodGet, base+"/"+mineNote, repTok, nil); r.status != http.StatusOK {
		t.Errorf("GET own note: %d %s, want 200", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodGet, base+"?order_id="+mineOrder, repTok, nil); r.status != http.StatusOK {
		t.Errorf("GET own note by order: %d %s, want 200", r.status, r.body)
	}
	for name, path := range map[string]string{
		"by id":                 base + "/" + otherNote,
		"by order":              base + "?order_id=" + otherOrder,
		"by an unknown order":   base + "?order_id=" + uuid.NewString(),
		"by an unknown note id": base + "/" + uuid.NewString(),
	} {
		if r := f.authedJSON(t, http.MethodGet, path, repTok, nil); r.status != http.StatusNotFound || errorCode(t, r.body) != "consignment_note_not_found" {
			t.Errorf("GET %s: %d %s, want 404 consignment_note_not_found", name, r.status, r.body)
		}
	}
	// writes: every transition on a note outside the scope is 404 and nothing runs
	for op, body := range map[string]any{
		"dispatch":   dispatchports.MarkDispatchedRequest{DocketNumber: "D1"},
		"in-transit": nil,
		"delivered":  nil,
		"failed":     dispatchports.MarkFailedRequest{Reason: "no"},
	} {
		r := f.authedJSON(t, http.MethodPost, base+"/"+otherNote+"/"+op, repTok, body)
		if r.status != http.StatusNotFound || errorCode(t, r.body) != "consignment_note_not_found" {
			t.Errorf("%s on an out-of-scope note: %d %s, want 404 consignment_note_not_found", op, r.status, r.body)
		}
	}
	if r := f.authedJSON(t, http.MethodGet, base+"/"+otherNote, owner.AccessToken, nil); r.status != http.StatusOK {
		t.Fatalf("owner GET note: %d %s", r.status, r.body)
	} else if got := f.noteStatus(t, r.body); got != "pending" {
		t.Errorf("out-of-scope note status = %q, want pending (no write ran)", got)
	}
	// create under a parent outside the scope: the answer of an unknown order, no note
	if r := f.authedJSON(t, http.MethodPost, base, repTok,
		dispatchports.CreateConsignmentNoteRequest{OrderID: otherOrder, CarrierName: "c", BoxCount: 1, WeightGrams: 1}); r.status != http.StatusNotFound || errorCode(t, r.body) != "order_not_found" {
		t.Errorf("create under an out-of-scope order: %d %s, want 404 order_not_found", r.status, r.body)
	}

	// an unknown order is 404 order_not_found for every caller, the all scope included
	for name, tok := range map[string]string{"owner": owner.AccessToken, "rep": repTok} {
		if r := f.authedJSON(t, http.MethodPost, base, tok,
			dispatchports.CreateConsignmentNoteRequest{OrderID: uuid.NewString(), CarrierName: "c", BoxCount: 1, WeightGrams: 1}); r.status != http.StatusNotFound || errorCode(t, r.body) != "order_not_found" {
			t.Errorf("%s: create for an unknown order: %d %s, want 404 order_not_found", name, r.status, r.body)
		}
	}

	// functional all: a dispatch executive reads and works every note, whatever the lead
	dx := f.createMember(t, owner, "dx")
	f.assignRole(t, owner.AccessToken, dx.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.DispatchExecutive))
	dxTok := f.loginToken(t, dx.email, dx.password)
	for _, id := range []string{mineNote, otherNote} {
		if r := f.authedJSON(t, http.MethodGet, base+"/"+id, dxTok, nil); r.status != http.StatusOK {
			t.Errorf("dispatch executive GET note: %d %s, want 200", r.status, r.body)
		}
	}
	if r := f.authedJSON(t, http.MethodPost, base+"/"+otherNote+"/failed", dxTok, dispatchports.MarkFailedRequest{Reason: "refused"}); r.status != http.StatusOK {
		t.Errorf("dispatch executive transition on any lead's note: %d %s, want 200", r.status, r.body)
	}
}

func (f e2eFixture) noteStatus(t *testing.T, body []byte) string {
	t.Helper()
	var n dispatchports.ConsignmentNoteDto
	if err := json.Unmarshal(body, &n); err != nil {
		t.Fatalf("decode note: %v %s", err, body)
	}
	return n.Status
}
