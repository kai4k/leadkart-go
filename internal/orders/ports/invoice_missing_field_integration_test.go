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
	crmdb "github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	identitydb "github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// Review t4 m6, through the real wiring: POST .../invoice answers 422 missing_field naming the record
// that misses a field invoicing needs, the company's state first, then the customer's; the order
// stays packed and no invoice exists; once both are filled the same order is invoiced.
func TestHTTP_Invoice_CompanyOrCustomerWithoutState(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "invstate")
	tok := owner.AccessToken
	_, orderPath := hosttest.PackedOrderID(t, f, tok, "INV-STATE")

	var order ordersports.OrderDto
	if r := f.AuthedJSON(t, http.MethodGet, orderPath, tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &order) != nil {
		t.Fatalf("read order: %d %s", r.Status, r.Body)
	}
	setAddress := func(street, city, district, state, stateCode, pincode string) {
		t.Helper()
		identitytest.EditTenant(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), func(p *identitydb.UpdateTenantParams) {
			p.AdminAddressStreet, p.AdminAddressCity, p.AdminAddressDistrict = street, city, district
			p.AdminAddressState, p.AdminAddressStateCode, p.AdminAddressPincode = state, stateCode, pincode
		})
	}
	setLeadState := func(state *string) {
		t.Helper()
		crmtest.EditLead(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), order.CustomerLeadID, func(p *crmdb.UpdateCrmLeadParams) { p.StateCode = state })
	}
	refused := func(kind, recordID, field string) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil)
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
			t.Fatalf("invoice: %d %s, want 422 missing_field", r.Status, r.Body)
		}
		if er.Missing.Kind != kind || er.Missing.RecordID != recordID || er.Missing.Field != field || er.Missing.Action != "invoicing" {
			t.Fatalf("invoice: missing %+v, want %s %s %s invoicing", er.Missing, kind, recordID, field)
		}
		var after ordersports.OrderDto
		if g := f.AuthedJSON(t, http.MethodGet, orderPath, tok, nil); g.Status != http.StatusOK || json.Unmarshal(g.Body, &after) != nil || after.State != "packed" {
			t.Fatalf("after the refusal the order is %q (%d %s), want packed", after.State, g.Status, g.Body)
		}
		if g := f.AuthedJSON(t, http.MethodGet, orderPath+"/invoice", tok, nil); g.Status != http.StatusNotFound {
			t.Fatalf("after the refusal the invoice read is %d %s, want 404", g.Status, g.Body)
		}
	}

	setAddress("", "", "", "", "", "")
	setLeadState(nil)
	refused("company", owner.TenantID, "state")
	setAddress("12 MG Road", "Bengaluru", "Bengaluru Urban", "Karnataka", "KA", "560001")
	refused("customer", order.CustomerLeadID, "state_code")
	karnataka := "29"
	setLeadState(&karnataka)
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil); r.Status != http.StatusOK {
		t.Fatalf("invoice once filled: %d %s", r.Status, r.Body)
	}
}
