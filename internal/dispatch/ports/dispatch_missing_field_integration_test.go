//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request HTTP uses
// t.Context().
//

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// Workbook importer Task 4, through the real wiring: goods leave only for a customer with an address
// and a pincode. A customer without them answers 422 missing_field naming the customer, the address
// first; the note stays pending; once filled, the same docket dispatches.
func TestHTTP_Dispatch_CustomerWithoutAddressOrPincode(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "dispaddr")
	tok := owner.AccessToken
	orderID := hosttest.InvoicedOrderID(t, f, tok, "DISP-ADDR")

	var order ordersports.OrderDto
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID, tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &order) != nil {
		t.Fatalf("read order: %d %s", r.Status, r.Body)
	}
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
		OrderID: orderID, CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 1000,
	})
	var created dispatchports.CreateConsignmentNoteResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
		t.Fatalf("create note: %d %s", r.Status, r.Body)
	}
	base := "/api/v1/dispatch/consignment-notes/" + created.ConsignmentNoteID

	setAddress := func(address, pincode string) {
		t.Helper()
		crmtest.SetLeadAddress(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), order.CustomerLeadID, address, pincode)
	}
	refused := func(field string) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, base+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BD-ADDR-1"})
		var er struct {
			Error   string `json:"error"`
			Missing struct {
				Kind     string `json:"kind"`
				RecordID string `json:"record_id"`
				Field    string `json:"field"`
				Action   string `json:"action"`
			} `json:"missing"`
		}
		if r.Status != http.StatusUnprocessableEntity || json.Unmarshal(r.Body, &er) != nil || er.Error != "missing_field" {
			t.Fatalf("dispatch: %d %s, want 422 missing_field", r.Status, r.Body)
		}
		if er.Missing.Kind != "customer" || er.Missing.RecordID != order.CustomerLeadID || er.Missing.Field != field || er.Missing.Action != "dispatch" {
			t.Fatalf("dispatch: missing %+v, want customer %s %s dispatch", er.Missing, order.CustomerLeadID, field)
		}
		var note dispatchports.ConsignmentNoteDto
		if g := f.AuthedJSON(t, http.MethodGet, base, tok, nil); g.Status != http.StatusOK || json.Unmarshal(g.Body, &note) != nil || note.Status != "pending" {
			t.Fatalf("after the refusal the note is %q (%d %s), want pending", note.Status, g.Status, g.Body)
		}
	}

	// The lead shows the gap the dispatch refuses on, at its stage (a prospect, never converted:
	// review t4 I1): one gap table drives the DTO and the action.
	shows := func(field string) {
		t.Helper()
		var lead struct {
			Stage         string `json:"stage"`
			MissingFields []struct {
				Field  string   `json:"field"`
				Blocks []string `json:"blocks"`
			} `json:"missing_fields"`
		}
		if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+order.CustomerLeadID, tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &lead) != nil {
			t.Fatalf("read the lead: %d %s", r.Status, r.Body)
		}
		if lead.Stage == "converted" {
			t.Fatal("the fixture's customer is a prospect; this proves the gap shows before conversion")
		}
		for _, g := range lead.MissingFields {
			if g.Field == field {
				if len(g.Blocks) != 1 || g.Blocks[0] != "dispatch" {
					t.Fatalf("gap %s blocks %v, want [dispatch]", field, g.Blocks)
				}
				return
			}
		}
		t.Fatalf("the lead's missing_fields %+v name no %s", lead.MissingFields, field)
	}

	setAddress("", "")
	shows("address")
	refused("address")
	setAddress("12 MG Road", "")
	shows("pincode")
	refused("pincode")
	setAddress("12 MG Road", "560001")
	if r := f.AuthedJSON(t, http.MethodPost, base+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BD-ADDR-1"}); r.Status != http.StatusOK {
		t.Fatalf("dispatch once filled: %d %s", r.Status, r.Body)
	}
}
