//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// The receivables review fix wave over HTTP: an own-scope rep cannot reach another rep's cheque or
// receivable (404 before anything else), a client date after the business day is refused, a receipt by
// cheque is logged in the register, and a series of PDCs is one entry.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestHTTP_Receivables_ReviewFixes_ScopeDatesChequeMethodAndSeries(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "rcvfix")
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString()) // another rep's customer
	_, orderID := f.QuoteAndOrder(t, owner.AccessToken, lead)
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.LoginToken(t, rep.Email, rep.Password)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	tomorrow := time.Now().UTC().AddDate(0, 0, 2).Format(time.DateOnly)

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", owner.AccessToken, ordersports.RecordChequeRequest{
		CustomerLeadID: lead, Number: "007701", DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", AmountPaise: 100000,
		ChequeDate: yesterday, ReceivedOn: yesterday, Allocations: []ordersports.ChequeAllocationDto{{OrderID: orderID, AmountPaise: 60000}},
	})
	var c ordersports.ChequeDto
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
		t.Fatalf("log cheque: %d %s", r.Status, r.Body)
	}
	if len(c.Allocations) != 1 || c.Allocations[0].OrderNumber == "" {
		t.Errorf("the allocation names its order (RCV-I16): %+v", c.Allocations)
	}
	base := "/api/v1/orders/cheques/" + c.ID

	// RCV-M13: an own-scope Sales Executive cannot reach another rep's cheque: 404, not 403 or 409
	if d := f.AuthedJSON(t, http.MethodGet, base, repTok, nil); d.Status != http.StatusNotFound || hosttest.ErrorCode(t, d.Body) != "cheque_not_found" {
		t.Errorf("rep reads another rep's cheque: %d %s", d.Status, d.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPut, base+"/allocations", repTok, ordersports.SetChequeAllocationsRequest{Allocations: []ordersports.ChequeAllocationDto{}}); d.Status != http.StatusNotFound {
		t.Errorf("rep changes another rep's cheque: %d %s", d.Status, d.Body)
	}
	if l := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/cheques", repTok, nil); l.Status != http.StatusOK {
		t.Fatalf("rep lists: %d %s", l.Status, l.Body)
	} else {
		var page ordersports.ListChequesResponse
		if json.Unmarshal(l.Body, &page) != nil || len(page.Items) != 0 {
			t.Errorf("the rep's list shows another rep's cheque: %s", l.Body)
		}
	}
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", repTok, ordersports.RecordChequeRequest{
		CustomerLeadID: lead, Number: "007702", DraweeBank: "HDFC Bank", DrawerName: "X", AmountPaise: 1, ChequeDate: yesterday,
	}); d.Status != http.StatusNotFound {
		t.Errorf("rep logs a cheque for another rep's customer: %d %s", d.Status, d.Body)
	}

	// RCV-I4: a date after the business day is refused
	if d := f.AuthedJSON(t, http.MethodPost, base+"/deposits", owner.AccessToken, ordersports.ChequeDayRequest{On: tomorrow}); d.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, d.Body) != "invalid_date" {
		t.Errorf("deposit dated after today: %d %s", d.Status, d.Body)
	}

	// RCV-I13: a receipt by cheque goes through the register
	if d := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath, owner.AccessToken, ordersports.RecordReceiptRequest{
		CustomerLeadID: lead, Method: "cheque", AmountPaise: 25000, ReceivedOn: yesterday, OrderID: orderID,
	}); d.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, d.Body) != "cheque_payment_use_register" {
		t.Errorf("a token by cheque by hand: %d %s", d.Status, d.Body)
	}

	// RCV-I14: a series of PDCs is one entry; a number in play refuses the whole series
	series := ordersports.RecordChequeSeriesRequest{CustomerLeadID: lead, DraweeBank: "SBI", DrawerName: "Sharma Medicos", ReceivedOn: yesterday,
		Cheques: []ordersports.ChequeSeriesItem{
			{Number: "008801", ChequeDate: time.Now().UTC().AddDate(0, 1, 0).Format(time.DateOnly), AmountPaise: 30000},
			{Number: "008802", ChequeDate: time.Now().UTC().AddDate(0, 2, 0).Format(time.DateOnly), AmountPaise: 30000},
		}}
	sr := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheque-series", owner.AccessToken, series)
	var ids ordersports.RecordChequeSeriesResponse
	if sr.Status != http.StatusCreated || json.Unmarshal(sr.Body, &ids) != nil || len(ids.IDs) != 2 {
		t.Fatalf("log a series: %d %s", sr.Status, sr.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheque-series", owner.AccessToken, series); d.Status != http.StatusConflict || hosttest.ErrorCode(t, d.Body) != "cheque_duplicate" {
		t.Errorf("the same series again: %d %s", d.Status, d.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheque-series", repTok, series); d.Status != http.StatusNotFound {
		t.Errorf("rep logs a series for another rep's customer: %d %s", d.Status, d.Body)
	}
}

// RCV-M13: an own-scope Sales Executive cannot read, or log a reminder on, another rep's receivable.
func TestHTTP_Receivables_AnotherRepsReceivableIsNotFound(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "rcvscope")
	hosttest.OrdersInvoicedOrder(t, f, owner.AccessToken)
	l := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/receivables", owner.AccessToken, nil)
	var list ordersports.ListReceivablesResponse
	if l.Status != http.StatusOK || json.Unmarshal(l.Body, &list) != nil || len(list.Items) != 1 {
		t.Fatalf("list: %d %s", l.Status, l.Body)
	}
	rec := list.Items[0]
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.LoginToken(t, rep.Email, rep.Password)

	if d := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/receivables/"+*rec.InvoiceID, repTok, nil); d.Status != http.StatusNotFound || hosttest.ErrorCode(t, d.Body) != "receivable_not_found" {
		t.Errorf("rep reads another rep's receivable: %d %s", d.Status, d.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/invoices/"+*rec.InvoiceID+"/reminders", repTok, ordersports.LogReminderRequest{Channel: "call"}); d.Status != http.StatusNotFound || hosttest.ErrorCode(t, d.Body) != "receivable_not_found" {
		t.Errorf("rep logs a reminder on another rep's receivable: %d %s", d.Status, d.Body)
	}
}
