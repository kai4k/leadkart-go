//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Customer accounts, company bank accounts and deposit slips over HTTP (backlog receivables, round 3):
// who may do what, the answers ADR 0074 names, and what a slip does to its cheques.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestHTTP_CustomerAccount_SetReadAndWhoMay(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "custacct")
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.LoginToken(t, rep.Email, rep.Password)
	path := "/api/v1/orders/customer-accounts/" + lead

	// nobody set anything: all defaults at version 0
	r := f.AuthedJSON(t, http.MethodGet, path, owner.AccessToken, nil)
	var acc ordersports.CustomerAccountDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &acc) != nil || acc.Version != 0 || acc.TermsDays != nil || acc.State != "ok" || acc.EffectiveTermsDays != 30 {
		t.Fatalf("default account: %d %s", r.Status, r.Body)
	}

	terms, limit := 60, int64(500000)
	set := ordersports.SetCustomerAccountRequest{TermsDays: &terms, LimitPaise: &limit, Hold: "auto", Reason: "agreed with the owner", ExpectedVersion: 0}
	r = f.AuthedJSON(t, http.MethodPut, path, owner.AccessToken, set)
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &acc) != nil || acc.Version != 1 || *acc.TermsDays != 60 || acc.EffectiveLimitPaise != 500000 {
		t.Fatalf("set account: %d %s", r.Status, r.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPut, path, owner.AccessToken, set); d.Status != http.StatusConflict || hosttest.ErrorCode(t, d.Body) != "version_conflict" {
		t.Errorf("stale version: %d %s", d.Status, d.Body)
	}
	set.ExpectedVersion, set.Reason = 1, ""
	if d := f.AuthedJSON(t, http.MethodPut, path, owner.AccessToken, set); d.Status != http.StatusUnprocessableEntity {
		t.Errorf("no reason: %d %s", d.Status, d.Body)
	}
	// a sales executive does not change terms and limits; and a customer that is not theirs is not found
	set.Reason = "x"
	if d := f.AuthedJSON(t, http.MethodPut, path, repTok, set); d.Status != http.StatusForbidden {
		t.Errorf("rep set: %d %s, want 403", d.Status, d.Body)
	}
	if d := f.AuthedJSON(t, http.MethodGet, path, repTok, nil); d.Status != http.StatusNotFound {
		t.Errorf("rep reads a customer that is not theirs: %d %s, want 404", d.Status, d.Body)
	}
	// a lead that is not the company's is the 404 of a lead that does not exist
	if d := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/customer-accounts/"+uuid.NewString(), owner.AccessToken, nil); d.Status != http.StatusNotFound {
		t.Errorf("unknown lead: %d %s", d.Status, d.Body)
	}
	// another company cannot read it
	other := f.RegisterAndLogin(t, "custacct-other")
	if d := f.AuthedJSON(t, http.MethodGet, path, other.AccessToken, nil); d.Status != http.StatusNotFound {
		t.Errorf("another company: %d %s, want 404", d.Status, d.Body)
	}

	// RCV-I12: the Customers list holds the account the owner set; a rep whose scope holds no such
	// customer sees an empty page; another company sees nothing of it
	listOf := func(tok string) ordersports.ListCustomerAccountsResponse {
		t.Helper()
		l := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/customer-accounts", tok, nil)
		var page ordersports.ListCustomerAccountsResponse
		if l.Status != http.StatusOK || json.Unmarshal(l.Body, &page) != nil {
			t.Fatalf("list customer accounts: %d %s", l.Status, l.Body)
		}
		return page
	}
	if page := listOf(owner.AccessToken); len(page.Items) != 1 || page.Items[0].CustomerLeadID != lead || page.Items[0].EffectiveTermsDays != 60 ||
		page.Items[0].Version != 1 || page.Items[0].OutstandingPaise != 0 || page.Items[0].CreditToApplyPaise != 0 || page.Items[0].OldestDueOn != nil {
		t.Errorf("owner's customers: %+v", page.Items)
	}
	if page := listOf(repTok); page.Items == nil || len(page.Items) != 0 {
		t.Errorf("rep's customers: %+v, want an empty page", page.Items)
	}
	if page := listOf(other.AccessToken); len(page.Items) != 0 {
		t.Errorf("another company's customers: %+v", page.Items)
	}
}

func TestHTTP_BankAccountsAndDepositSlips_MakeDepositClear(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	hosttest.StartOrderEventStack(t, f.Pool) // the cheque token: the order takes the cleared cheque by event
	owner := f.RegisterAndLogin(t, "slips")
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, orderID := f.QuoteAndOrder(t, owner.AccessToken, lead)
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.LoginToken(t, rep.Email, rep.Password)

	// the company's bank accounts: the number is write-only, a rep neither reads nor adds one
	bank := companysettingsports.BankAccountRequest{Name: "HDFC current", Bank: "HDFC Bank", Branch: "Andheri", IFSC: "HDFC0000123", AccountNumber: "50100012345678"}
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/company/bank-accounts", owner.AccessToken, bank)
	var acct companysettingsports.BankAccountDto
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &acct) != nil || acct.AccountNumberMasked != "****5678" || !acct.Active {
		t.Fatalf("add bank account: %d %s", r.Status, r.Body)
	}
	bad := bank
	bad.IFSC = "nope"
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/company/bank-accounts", owner.AccessToken, bad); d.Status != http.StatusUnprocessableEntity {
		t.Errorf("bad ifsc: %d %s", d.Status, d.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/company/bank-accounts", repTok, bank); d.Status != http.StatusForbidden {
		t.Errorf("rep adds: %d %s", d.Status, d.Body)
	}
	if d := f.AuthedJSON(t, http.MethodGet, "/api/v1/company/bank-accounts", repTok, nil); d.Status != http.StatusForbidden {
		t.Errorf("rep reads: %d %s", d.Status, d.Body)
	}
	l := f.AuthedJSON(t, http.MethodGet, "/api/v1/company/bank-accounts", owner.AccessToken, nil)
	var list companysettingsports.ListBankAccountsResponse
	if l.Status != http.StatusOK || json.Unmarshal(l.Body, &list) != nil || len(list.Items) != 1 || list.Items[0].ID != acct.ID || list.HasMore {
		t.Fatalf("list accounts: %d %s", l.Status, l.Body)
	}

	// a cheque in hand, then a slip for it
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	cr := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", owner.AccessToken, ordersports.RecordChequeRequest{
		CustomerLeadID: lead, Number: "004601", DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", AmountPaise: 100000,
		ChequeDate: day, ReceivedOn: day, Allocations: []ordersports.ChequeAllocationDto{{OrderID: orderID, AmountPaise: 60000}},
	})
	var chq ordersports.ChequeDto
	if cr.Status != http.StatusCreated || json.Unmarshal(cr.Body, &chq) != nil {
		t.Fatalf("log cheque: %d %s", cr.Status, cr.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", repTok, ordersports.CreateDepositSlipRequest{BankAccountID: acct.ID, ChequeIDs: []string{chq.ID}}); d.Status != http.StatusForbidden {
		t.Errorf("rep makes a slip: %d %s", d.Status, d.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", owner.AccessToken, ordersports.CreateDepositSlipRequest{BankAccountID: uuid.NewString(), ChequeIDs: []string{chq.ID}}); d.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, d.Body) != "bank_account_not_found" {
		t.Errorf("unknown bank account: %d %s", d.Status, d.Body)
	}
	sr := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", owner.AccessToken, ordersports.CreateDepositSlipRequest{BankAccountID: acct.ID, ChequeIDs: []string{chq.ID}})
	var slip ordersports.DepositSlipDto
	if sr.Status != http.StatusCreated || json.Unmarshal(sr.Body, &slip) != nil || slip.NumberDisplay != "DS-0001" || slip.State != "draft" || slip.ChequeCount != 1 || slip.TotalPaise != 100000 {
		t.Fatalf("make slip: %d %s", sr.Status, sr.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", owner.AccessToken, ordersports.CreateDepositSlipRequest{BankAccountID: acct.ID, ChequeIDs: []string{chq.ID}}); d.Status != http.StatusConflict || hosttest.ErrorCode(t, d.Body) != "cheque_on_open_slip" {
		t.Errorf("a cheque on two open slips: %d %s", d.Status, d.Body)
	}
	// the cheque goes to the bank with its slip, never alone: the refusal names the slip (RCV-I6)
	alone := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques/"+chq.ID+"/deposits", owner.AccessToken, nil)
	var onSlip ordersports.ChequeOnOpenSlipProblem
	if alone.Status != http.StatusConflict || json.Unmarshal(alone.Body, &onSlip) != nil || onSlip.Error != "cheque_on_open_slip" || onSlip.SlipNumber != "DS-0001" {
		t.Errorf("deposit a cheque of a draft slip alone: %d %s", alone.Status, alone.Body)
	}
	// an empty slip is refused (RCV-I17)
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", owner.AccessToken, ordersports.CreateDepositSlipRequest{BankAccountID: acct.ID, ChequeIDs: []string{}}); d.Status != http.StatusUnprocessableEntity {
		t.Errorf("an empty slip: %d %s", d.Status, d.Body)
	}
	base := "/api/v1/orders/deposit-slips/" + slip.ID
	if d := f.AuthedJSON(t, http.MethodGet, base, owner.AccessToken, nil); d.Status != http.StatusOK || json.Unmarshal(d.Body, &slip) != nil || len(slip.Cheques) != 1 || slip.Cheques[0].Number != "004601" {
		t.Fatalf("slip detail: %d %s", d.Status, d.Body)
	}

	// deposit the slip: every cheque on it goes to the bank
	r = f.AuthedJSON(t, http.MethodPost, base+"/deposits", owner.AccessToken, nil)
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &slip) != nil || slip.State != "deposited" || slip.DepositOn == nil {
		t.Fatalf("deposit slip: %d %s", r.Status, r.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, base+"/deposits", owner.AccessToken, nil); d.Status != http.StatusConflict || hosttest.ErrorCode(t, d.Body) != "deposit_slip_not_draft" {
		t.Errorf("deposit twice: %d %s", d.Status, d.Body)
	}
	cg := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/cheques/"+chq.ID, owner.AccessToken, nil)
	if cg.Status != http.StatusOK || json.Unmarshal(cg.Body, &chq) != nil || chq.State != "deposited" {
		t.Fatalf("cheque after the slip is deposited: %d %s", cg.Status, cg.Body)
	}
	// clear the slip: the cheque becomes money
	if d := f.AuthedJSON(t, http.MethodPost, base+"/clearances", owner.AccessToken, ordersports.DepositSlipDayRequest{ExceptChequeIDs: []string{uuid.NewString()}}); d.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, d.Body) != "except_cheque_not_on_slip" {
		t.Errorf("excepting a cheque that is not on the slip: %d %s", d.Status, d.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, base+"/clearances", owner.AccessToken, nil); d.Status != http.StatusOK {
		t.Fatalf("clear slip: %d %s", d.Status, d.Body)
	}
	cg = f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/cheques/"+chq.ID, owner.AccessToken, nil)
	if cg.Status != http.StatusOK || json.Unmarshal(cg.Body, &chq) != nil || chq.State != "cleared" {
		t.Fatalf("cheque after the slip clears: %d %s", cg.Status, cg.Body)
	}
	pr := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID+"/payments", owner.AccessToken, nil)
	var pays ordersports.ListPaymentsResponse
	if pr.Status != http.StatusOK || json.Unmarshal(pr.Body, &pays) != nil || len(pays.Payments) != 1 || pays.Payments[0].Kind != "full" || pays.Payments[0].AmountPaise != 60000 {
		t.Fatalf("payments after clearance: %d %s (a cleared cheque line is a full payment)", pr.Status, pr.Body)
	}
	// the order had no token: it takes the cleared line as its token by event, in its own transaction
	hosttest.WaitFor(t, "the order takes the cleared cheque as its token", func() bool {
		var ord ordersports.OrderDto
		od := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID, owner.AccessToken, nil)
		return od.Status == http.StatusOK && json.Unmarshal(od.Body, &ord) == nil && ord.State == "token_paid"
	})

	// the slip list
	sl := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/deposit-slips", owner.AccessToken, nil)
	var slips ordersports.ListDepositSlipsResponse
	if sl.Status != http.StatusOK || json.Unmarshal(sl.Body, &slips) != nil || len(slips.Items) != 1 || slips.Items[0].ChequeCount != 1 {
		t.Errorf("slip list: %d %s", sl.Status, sl.Body)
	}
	// another company cannot reach it
	other := f.RegisterAndLogin(t, "slips-other")
	if d := f.AuthedJSON(t, http.MethodGet, base, other.AccessToken, nil); d.Status != http.StatusNotFound || hosttest.ErrorCode(t, d.Body) != "deposit_slip_not_found" {
		t.Errorf("another company reads the slip: %d %s", d.Status, d.Body)
	}
}
