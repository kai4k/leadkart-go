//go:build integration

// arch-test:no-timeout-needed — newE2EFixture bounds container startup; per-request HTTP uses
// t.Context().
//
// arch-test:raw-sql-justified — clears and restores the company's address and the customer lead's
// state as the company (a company or a customer imported without them; the profile routes fill a
// gap but the fixture must first make one).

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// Review t4 m6, through the real wiring: POST .../invoice answers 422 missing_field naming the record
// that misses a field invoicing needs, the company's state first, then the customer's; the order
// stays packed and no invoice exists; once both are filled the same order is invoiced.
func TestE2E_Invoice_CompanyOrCustomerWithoutState(t *testing.T) {
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "invstate")
	tok := owner.AccessToken
	_, orderPath := packedOrderID(t, f, tok, "INV-STATE")

	var order ordersports.OrderDto
	if r := f.authedJSON(t, http.MethodGet, orderPath, tok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &order) != nil {
		t.Fatalf("read order: %d %s", r.status, r.body)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), owner.TenantID, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}); err != nil {
			t.Fatalf("fixture write: %v", err)
		}
	}
	const companyAddress = `UPDATE identity.tenants
SET admin_address_street = $2, admin_address_city = $3, admin_address_district = $4,
    admin_address_state = $5, admin_address_state_code = $6, admin_address_pincode = $7
WHERE id = $1`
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

	exec(companyAddress, owner.TenantID, "", "", "", "", "", "")
	exec(`UPDATE crm.crm_leads SET state_code = NULL WHERE tenant_id = $1 AND id = $2`, owner.TenantID, order.CustomerLeadID)
	refused("company", owner.TenantID, "state")
	exec(companyAddress, owner.TenantID, "12 MG Road", "Bengaluru", "Bengaluru Urban", "Karnataka", "KA", "560001")
	refused("customer", order.CustomerLeadID, "state_code")
	exec(`UPDATE crm.crm_leads SET state_code = '29' WHERE tenant_id = $1 AND id = $2`, owner.TenantID, order.CustomerLeadID)
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil); r.status != http.StatusOK {
		t.Fatalf("invoice once filled: %d %s", r.status, r.body)
	}
}
