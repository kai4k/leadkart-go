//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup;
// per-request HTTP uses t.Context().

// End-to-end HTTP contract test for the Dispatch surface: consignment-note
// create (manual route) → reads → carrier status lifecycle through the real
// ServeMux + authz gates.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// TestHTTP_Dispatch_ConsignmentLifecycle drives create → get-by-order →
// dispatch(docket) → in-transit → delivered, then proves terminal-state 409
// and idempotent re-create (200 already_existed).
func TestHTTP_Dispatch_ConsignmentLifecycle(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "dispatchflow")
	tok := owner.AccessToken
	orderID := hosttest.InvoicedOrderID(t, f, tok, "DISP-FLOW")

	// Create the slot.
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
		OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500,
	})
	if resp.Status != http.StatusCreated {
		t.Fatalf("create: status %d body %s", resp.Status, resp.Body)
	}
	var created dispatchports.CreateConsignmentNoteResponse
	if err := json.Unmarshal(resp.Body, &created); err != nil {
		t.Fatalf("create decode: %v", err)
	}
	if created.AlreadyExisted {
		t.Fatal("fresh create flagged already_existed")
	}

	// Idempotent re-create for the same order → 200 + already_existed.
	resp = f.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
		OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500,
	})
	if resp.Status != http.StatusOK {
		t.Fatalf("re-create: status %d want 200 body %s", resp.Status, resp.Body)
	}

	// Get by order.
	resp = f.AuthedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes?order_id="+orderID, tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("get by order: status %d body %s", resp.Status, resp.Body)
	}
	var note dispatchports.ConsignmentNoteDto
	if err := json.Unmarshal(resp.Body, &note); err != nil {
		t.Fatalf("get decode: %v", err)
	}
	if note.Status != "pending" || note.ID != created.ConsignmentNoteID {
		t.Fatalf("note status=%s id=%s want pending/%s", note.Status, note.ID, created.ConsignmentNoteID)
	}

	base := "/api/v1/dispatch/consignment-notes/" + note.ID

	// pending → dispatching → dispatched (docket) → in_transit → delivered.
	resp = f.AuthedJSON(t, http.MethodPost, base+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BD-12345"})
	if resp.Status != http.StatusOK {
		t.Fatalf("dispatch: status %d body %s", resp.Status, resp.Body)
	}
	hosttest.WaitFor(t, "the dispatch saga settles the note", func() bool {
		var n dispatchports.ConsignmentNoteDto
		return json.Unmarshal(f.AuthedJSON(t, http.MethodGet, base, tok, nil).Body, &n) == nil && n.Status == "dispatched"
	})
	for _, step := range []string{"/in-transit", "/delivered"} {
		resp = f.AuthedJSON(t, http.MethodPost, base+step, tok, nil)
		if resp.Status != http.StatusOK {
			t.Fatalf("%s: status %d body %s", step, resp.Status, resp.Body)
		}
	}

	resp = f.AuthedJSON(t, http.MethodGet, base, tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("get by id: status %d body %s", resp.Status, resp.Body)
	}
	if err := json.Unmarshal(resp.Body, &note); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if note.Status != "delivered" || note.DocketNumber != "BD-12345" {
		t.Fatalf("note status=%s docket=%s want delivered/BD-12345", note.Status, note.DocketNumber)
	}

	// Terminal guard: failing a delivered note → 409.
	resp = f.AuthedJSON(t, http.MethodPost, base+"/failed", tok, dispatchports.MarkFailedRequest{Reason: "late"})
	if resp.Status != http.StatusConflict {
		t.Fatalf("fail delivered: status %d want 409 body %s", resp.Status, resp.Body)
	}

	// Anonymous → 401.
	resp = f.AuthedJSON(t, http.MethodGet, base, "", nil)
	if resp.Status != http.StatusUnauthorized {
		t.Fatalf("anon get: status %d want 401", resp.Status)
	}
}
