//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// The cheque register over HTTP (backlog receivables): who may log, who may move a cheque
// through the bank, what clearance writes, and the errors each step names.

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

func TestHTTP_Cheques_LogDepositClear_AndWhoMayDoWhat(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "cheques")
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, orderID := f.QuoteAndOrder(t, owner.AccessToken, lead)
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.LoginToken(t, rep.Email, rep.Password)

	body := ordersports.RecordChequeRequest{
		CustomerLeadID: lead, Number: "004521", DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", AmountPaise: 100000,
		ChequeDate: "2020-01-01", ReceivedOn: "2020-01-01", Allocations: []ordersports.ChequeAllocationDto{{OrderID: orderID, AmountPaise: 60000}},
	}

	// a cheque dated years ago can be logged, but can never be put to the bank
	body.Number = "004520"
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", owner.AccessToken, body)
	var stale ordersports.ChequeDto
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &stale) != nil {
		t.Fatalf("log stale cheque: %d %s", r.Status, r.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques/"+stale.ID+"/deposits", owner.AccessToken, nil); d.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, d.Body) != "cheque_stale" {
		t.Fatalf("deposit a stale cheque: %d %s", d.Status, d.Body)
	}
	body.Number = "004521"

	body.ChequeDate, body.ReceivedOn = time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly), time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", owner.AccessToken, body)
	var c ordersports.ChequeDto
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil || c.State != "in_hand" || c.UnallocatedPaise != 40000 {
		t.Fatalf("log cheque: %d %s", r.Status, r.Body)
	}
	base := "/api/v1/orders/cheques/" + c.ID

	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", owner.AccessToken, body); d.Status != http.StatusConflict || hosttest.ErrorCode(t, d.Body) != "cheque_duplicate" {
		t.Errorf("duplicate: %d %s", d.Status, d.Body)
	}
	// the sales executive may log (payments.record) but not move a cheque through the bank
	if d := f.AuthedJSON(t, http.MethodPost, base+"/deposits", repTok, nil); d.Status != http.StatusForbidden {
		t.Errorf("rep deposit: %d %s, want 403", d.Status, d.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, base+"/clearances", owner.AccessToken, nil); d.Status != http.StatusConflict || hosttest.ErrorCode(t, d.Body) != "invalid_cheque_transition" {
		t.Errorf("clear before deposit: %d %s", d.Status, d.Body)
	}

	r = f.AuthedJSON(t, http.MethodPost, base+"/deposits", owner.AccessToken, nil)
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &c) != nil || c.State != "deposited" {
		t.Fatalf("deposit: %d %s", r.Status, r.Body)
	}
	if l := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/cheques?view=in_clearing", owner.AccessToken, nil); l.Status != http.StatusOK {
		t.Fatalf("list: %d %s", l.Status, l.Body)
	} else {
		var page ordersports.ListChequesResponse
		if json.Unmarshal(l.Body, &page) != nil || len(page.Items) != 1 || page.Items[0].ID != c.ID {
			t.Errorf("in_clearing list: %s", l.Body)
		}
	}
	if l := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/cheques?view=nonsense", owner.AccessToken, nil); l.Status != http.StatusBadRequest || hosttest.ErrorCode(t, l.Body) != "invalid_cheque_view" {
		t.Errorf("bad view: %d %s", l.Status, l.Body)
	}

	// no payment yet: the cheque is not money until it clears
	pay := func() ordersports.ListPaymentsResponse {
		pr := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID+"/payments", owner.AccessToken, nil)
		var l ordersports.ListPaymentsResponse
		if pr.Status != http.StatusOK || json.Unmarshal(pr.Body, &l) != nil {
			t.Fatalf("payments: %d %s", pr.Status, pr.Body)
		}
		return l
	}
	if n := len(pay().Payments); n != 0 {
		t.Fatalf("payments before clearance = %d", n)
	}
	r = f.AuthedJSON(t, http.MethodPost, base+"/clearances", owner.AccessToken, nil)
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &c) != nil || c.State != "cleared" {
		t.Fatalf("clear: %d %s", r.Status, r.Body)
	}
	got := pay().Payments
	if len(got) != 1 || got[0].AmountPaise != 60000 || got[0].Method != "cheque" {
		t.Fatalf("payments after clearance: %+v", got)
	}

	// another company's cheque id is the 404 of a cheque that does not exist
	other := f.RegisterAndLogin(t, "cheques-other")
	if d := f.AuthedJSON(t, http.MethodGet, base, other.AccessToken, nil); d.Status != http.StatusNotFound || hosttest.ErrorCode(t, d.Body) != "cheque_not_found" {
		t.Errorf("another company reads it: %d %s", d.Status, d.Body)
	}
}

// Apply credit plan 2 T2: a money write moves no order. Clearing a cheque writes a full payment and its paid event;
// the order, waiting for its token, takes the line as its token in its own transaction. A return memo after clearance
// takes the money back, and the order gives the token back the same way.
func TestHTTP_ChequeTokenAdvancesTheOrderByEvent(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	hosttest.StartOrderEventStack(t, f.Pool)
	owner := f.RegisterAndLogin(t, "cheque-token")
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, orderID := f.QuoteAndOrder(t, owner.AccessToken, lead)
	orderState := func() string {
		var o ordersports.OrderDto
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID, owner.AccessToken, nil)
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &o) != nil {
			t.Fatalf("read the order: %d %s", r.Status, r.Body)
		}
		return o.State
	}
	if s := orderState(); s != "quotation_approved" {
		t.Fatalf("a new order waits for its token: %s", s)
	}

	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", owner.AccessToken, ordersports.RecordChequeRequest{
		CustomerLeadID: lead, Number: "004701", DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", AmountPaise: 25000,
		ChequeDate: day, ReceivedOn: day, Allocations: []ordersports.ChequeAllocationDto{{OrderID: orderID, AmountPaise: 25000}},
	})
	var chq ordersports.ChequeDto
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &chq) != nil {
		t.Fatalf("record: %d %s", r.Status, r.Body)
	}
	base := "/api/v1/orders/cheques/" + chq.ID
	if d := f.AuthedJSON(t, http.MethodPost, base+"/deposits", owner.AccessToken, nil); d.Status != http.StatusOK {
		t.Fatalf("deposit: %d %s", d.Status, d.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, base+"/clearances", owner.AccessToken, nil); d.Status != http.StatusOK {
		t.Fatalf("clear: %d %s", d.Status, d.Body)
	}
	pr := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID+"/payments", owner.AccessToken, nil)
	var pays ordersports.ListPaymentsResponse
	if pr.Status != http.StatusOK || json.Unmarshal(pr.Body, &pays) != nil || len(pays.Payments) != 1 || pays.Payments[0].Kind != "full" {
		t.Fatalf("payments after clearance: %d %s (a cleared cheque line is a full payment)", pr.Status, pr.Body)
	}
	hosttest.WaitFor(t, "the order takes the cleared cheque as its token", func() bool { return orderState() == "token_paid" })

	// the bank returns the cheque after it cleared: the money is taken back, then the token
	if d := f.AuthedJSON(t, http.MethodPost, base+"/bounces", owner.AccessToken, ordersports.BounceChequeRequest{Reason: "insufficient_funds"}); d.Status != http.StatusOK {
		t.Fatalf("bounce after clearance: %d %s", d.Status, d.Body)
	}
	hosttest.WaitFor(t, "the order gives the token back", func() bool { return orderState() == "quotation_approved" })
}
