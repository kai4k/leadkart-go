//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 N-9, W3, W11: a consignment note follows its order's lead scope (the caller's
// orders scope; no second set of scope permissions), and the dispatch function holds the
// all scope on orders. Outside the scope a note is as one that does not exist.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

func TestHTTP_ConsignmentNotes_FollowTheOrderLeadScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "cnscope")
	d := permission.IdentityPermissions.Dispatch.ConsignmentNotes
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	// the permission by override, with the sales (own) orders scope: sees only notes of their own orders
	f.GrantOverrides(t, owner.AccessToken, rep.MembershipID, []string{d.Read, d.Manage}, nil)
	repTok := f.LoginToken(t, rep.Email, rep.Password)
	mineLead := f.SeedLeadAssignedTo(t, owner.TenantID, rep.MembershipID)
	otherLead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, mineOrder := f.QuoteAndOrder(t, owner.AccessToken, mineLead)
	_, otherOrder := f.QuoteAndOrder(t, owner.AccessToken, otherLead)
	note := func(orderID string) string {
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", owner.AccessToken,
			dispatchports.CreateConsignmentNoteRequest{OrderID: orderID, CarrierName: "c", BoxCount: 1, WeightGrams: 1})
		var c dispatchports.CreateConsignmentNoteResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("owner create note: %d %s", r.Status, r.Body)
		}
		return c.ConsignmentNoteID
	}
	mineNote, otherNote := note(mineOrder), note(otherOrder)
	base := "/api/v1/dispatch/consignment-notes"

	// reads
	if r := f.AuthedJSON(t, http.MethodGet, base+"/"+mineNote, repTok, nil); r.Status != http.StatusOK {
		t.Errorf("GET own note: %d %s, want 200", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodGet, base+"?order_id="+mineOrder, repTok, nil); r.Status != http.StatusOK {
		t.Errorf("GET own note by order: %d %s, want 200", r.Status, r.Body)
	}
	for name, path := range map[string]string{
		"by id":                 base + "/" + otherNote,
		"by order":              base + "?order_id=" + otherOrder,
		"by an unknown order":   base + "?order_id=" + uuid.NewString(),
		"by an unknown note id": base + "/" + uuid.NewString(),
	} {
		if r := f.AuthedJSON(t, http.MethodGet, path, repTok, nil); r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "consignment_note_not_found" {
			t.Errorf("GET %s: %d %s, want 404 consignment_note_not_found", name, r.Status, r.Body)
		}
	}
	// writes: every transition on a note outside the scope is 404 and nothing runs
	for op, body := range map[string]any{
		"dispatch":   dispatchports.MarkDispatchedRequest{DocketNumber: "D1"},
		"in-transit": nil,
		"delivered":  nil,
		"failed":     dispatchports.MarkFailedRequest{Reason: "no"},
	} {
		r := f.AuthedJSON(t, http.MethodPost, base+"/"+otherNote+"/"+op, repTok, body)
		if r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "consignment_note_not_found" {
			t.Errorf("%s on an out-of-scope note: %d %s, want 404 consignment_note_not_found", op, r.Status, r.Body)
		}
	}
	if r := f.AuthedJSON(t, http.MethodGet, base+"/"+otherNote, owner.AccessToken, nil); r.Status != http.StatusOK {
		t.Fatalf("owner GET note: %d %s", r.Status, r.Body)
	} else if got := f.NoteStatus(t, r.Body); got != "pending" {
		t.Errorf("out-of-scope note status = %q, want pending (no write ran)", got)
	}
	// create under a parent outside the scope: the answer of an unknown order, no note
	if r := f.AuthedJSON(t, http.MethodPost, base, repTok,
		dispatchports.CreateConsignmentNoteRequest{OrderID: otherOrder, CarrierName: "c", BoxCount: 1, WeightGrams: 1}); r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "order_not_found" {
		t.Errorf("create under an out-of-scope order: %d %s, want 404 order_not_found", r.Status, r.Body)
	}

	// an unknown order is 404 order_not_found for every caller, the all scope included
	for name, tok := range map[string]string{"owner": owner.AccessToken, "rep": repTok} {
		if r := f.AuthedJSON(t, http.MethodPost, base, tok,
			dispatchports.CreateConsignmentNoteRequest{OrderID: uuid.NewString(), CarrierName: "c", BoxCount: 1, WeightGrams: 1}); r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "order_not_found" {
			t.Errorf("%s: create for an unknown order: %d %s, want 404 order_not_found", name, r.Status, r.Body)
		}
	}

	// functional all: a dispatch executive reads and works every note, whatever the lead
	dx := f.CreateMember(t, owner, "dx")
	f.AssignRole(t, owner.AccessToken, dx.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.DispatchExecutive))
	dxTok := f.LoginToken(t, dx.Email, dx.Password)
	for _, id := range []string{mineNote, otherNote} {
		if r := f.AuthedJSON(t, http.MethodGet, base+"/"+id, dxTok, nil); r.Status != http.StatusOK {
			t.Errorf("dispatch executive GET note: %d %s, want 200", r.Status, r.Body)
		}
	}
	if r := f.AuthedJSON(t, http.MethodPost, base+"/"+otherNote+"/failed", dxTok, dispatchports.MarkFailedRequest{Reason: "refused"}); r.Status != http.StatusOK {
		t.Errorf("dispatch executive transition on any lead's note: %d %s, want 200", r.Status, r.Body)
	}
}
