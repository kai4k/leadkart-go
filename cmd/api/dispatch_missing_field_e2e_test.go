//go:build integration

// arch-test:no-timeout-needed — newE2EFixture bounds container startup; per-request HTTP uses
// t.Context().
//
// arch-test:raw-sql-justified — clears and restores the customer lead's address and pincode as the
// company (an imported customer may have neither; the CRM PATCH fills a gap but never clears one).

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// Workbook importer Task 4, through the real wiring: goods leave only for a customer with an address
// and a pincode. A customer without them answers 422 missing_field naming the customer, the address
// first; the note stays pending; once filled, the same docket dispatches.
func TestE2E_Dispatch_CustomerWithoutAddressOrPincode(t *testing.T) {
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "dispaddr")
	tok := owner.AccessToken
	orderID := invoicedOrderID(t, f, tok, "DISP-ADDR")

	var order ordersports.OrderDto
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID, tok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &order) != nil {
		t.Fatalf("read order: %d %s", r.status, r.body)
	}
	r := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
		OrderID: orderID, CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 1000,
	})
	var created dispatchports.CreateConsignmentNoteResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
		t.Fatalf("create note: %d %s", r.status, r.body)
	}
	base := "/api/v1/dispatch/consignment-notes/" + created.ConsignmentNoteID

	setAddress := func(address, pincode string) {
		t.Helper()
		if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), owner.TenantID, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE crm.crm_leads SET address_line1 = $3, pincode = $4 WHERE tenant_id = $1 AND id = $2`,
				owner.TenantID, order.CustomerLeadID, address, pincode)
			return err
		}); err != nil {
			t.Fatalf("set the customer's address: %v", err)
		}
	}
	refused := func(field string) {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, base+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BD-ADDR-1"})
		var er struct {
			Error   string `json:"error"`
			Missing struct {
				Kind     string `json:"kind"`
				RecordID string `json:"record_id"`
				Field    string `json:"field"`
				Action   string `json:"action"`
			} `json:"missing"`
		}
		if r.status != http.StatusUnprocessableEntity || json.Unmarshal(r.body, &er) != nil || er.Error != "missing_field" {
			t.Fatalf("dispatch: %d %s, want 422 missing_field", r.status, r.body)
		}
		if er.Missing.Kind != "customer" || er.Missing.RecordID != order.CustomerLeadID || er.Missing.Field != field || er.Missing.Action != "dispatch" {
			t.Fatalf("dispatch: missing %+v, want customer %s %s dispatch", er.Missing, order.CustomerLeadID, field)
		}
		var note dispatchports.ConsignmentNoteDto
		if g := f.authedJSON(t, http.MethodGet, base, tok, nil); g.status != http.StatusOK || json.Unmarshal(g.body, &note) != nil || note.Status != "pending" {
			t.Fatalf("after the refusal the note is %q (%d %s), want pending", note.Status, g.status, g.body)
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
		if r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+order.CustomerLeadID, tok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &lead) != nil {
			t.Fatalf("read the lead: %d %s", r.status, r.body)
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
	if r := f.authedJSON(t, http.MethodPost, base+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BD-ADDR-1"}); r.status != http.StatusOK {
		t.Fatalf("dispatch once filled: %d %s", r.status, r.body)
	}
}
