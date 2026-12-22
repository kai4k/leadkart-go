//go:build integration

// arch-test:no-timeout-needed — newE2EFixture bounds container startup; per-request HTTP uses
// t.Context().
//
// arch-test:raw-sql-reason — clears and restores the company's address and the customer lead's
// state as the company (a company or a customer imported without them; the profile routes fill a
// gap but the fixture must first make one).

package main

import (
	"encoding/json"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"net/http"
	"testing"

	crmdb "github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	identitydb "github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// Review t4 m6, through the real wiring: POST .../invoice answers 422 missing_field naming the record
// that misses a field invoicing needs, the company's state first, then the customer's; the order
// stays packed and no invoice exists; once both are filled the same order is invoiced.
func TestE2E_Invoice_CompanyOrCustomerWithoutState(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "invstate")
	tok := owner.AccessToken
	_, orderPath := packedOrderID(t, f, tok, "INV-STATE")

	var order ordersports.OrderDto
	if r := f.authedJSON(t, http.MethodGet, orderPath, tok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &order) != nil {
		t.Fatalf("read order: %d %s", r.status, r.body)
	}
	setAddress := func(street, city, district, state, stateCode, pincode string) {
		t.Helper()
		identitytest.EditTenant(t.Context(), t, f.Pool, tenant.ID(owner.TenantID), func(p *identitydb.UpdateTenantParams) {
			p.AdminAddressStreet, p.AdminAddressCity, p.AdminAddressDistrict = street, city, district
			p.AdminAddressState, p.AdminAddressStateCode, p.AdminAddressPincode = state, stateCode, pincode
		})
	}
	setLeadState := func(state *string) {
		t.Helper()
		crmtest.EditLead(t.Context(), t, f.Pool, tenant.ID(owner.TenantID), order.CustomerLeadID, func(p *crmdb.UpdateCrmLeadParams) { p.StateCode = state })
	}
	refused := func(kind, recordID, field string) {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil)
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
			t.Fatalf("invoice: %d %s, want 422 missing_field", r.status, r.body)
		}
		if er.Missing.Kind != kind || er.Missing.RecordID != recordID || er.Missing.Field != field || er.Missing.Action != "invoicing" {
			t.Fatalf("invoice: missing %+v, want %s %s %s invoicing", er.Missing, kind, recordID, field)
		}
		var after ordersports.OrderDto
		if g := f.authedJSON(t, http.MethodGet, orderPath, tok, nil); g.status != http.StatusOK || json.Unmarshal(g.body, &after) != nil || after.State != "packed" {
			t.Fatalf("after the refusal the order is %q (%d %s), want packed", after.State, g.status, g.body)
		}
		if g := f.authedJSON(t, http.MethodGet, orderPath+"/invoice", tok, nil); g.status != http.StatusNotFound {
			t.Fatalf("after the refusal the invoice read is %d %s, want 404", g.status, g.body)
		}
	}

	setAddress("", "", "", "", "", "")
	setLeadState(nil)
	refused("company", owner.TenantID, "state")
	setAddress("12 MG Road", "Bengaluru", "Bengaluru Urban", "Karnataka", "KA", "560001")
	refused("customer", order.CustomerLeadID, "state_code")
	karnataka := "29"
	setLeadState(&karnataka)
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil); r.status != http.StatusOK {
		t.Fatalf("invoice once filled: %d %s", r.status, r.body)
	}
}
