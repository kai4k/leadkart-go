//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Customer accounts, company bank accounts and deposit slips over HTTP (backlog receivables, round 3):
// who may do what, the answers ADR 0074 names, and what a slip does to its cheques.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestE2E_CustomerAccount_SetReadAndWhoMay(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "custacct")
	lead := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.loginToken(t, rep.email, rep.password)
	path := "/api/v1/orders/customer-accounts/" + lead

	// nobody set anything: all defaults at version 0
	r := f.authedJSON(t, http.MethodGet, path, owner.AccessToken, nil)
	var acc ordersports.CustomerAccountDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &acc) != nil || acc.Version != 0 || acc.TermsDays != nil || acc.State != "ok" || acc.EffectiveTermsDays != 30 {
		t.Fatalf("default account: %d %s", r.status, r.body)
	}

	terms, limit := 60, int64(500000)
	set := ordersports.SetCustomerAccountRequest{TermsDays: &terms, LimitPaise: &limit, Hold: "auto", Reason: "agreed with the owner", ExpectedVersion: 0}
	r = f.authedJSON(t, http.MethodPut, path, owner.AccessToken, set)
	if r.status != http.StatusOK || json.Unmarshal(r.body, &acc) != nil || acc.Version != 1 || *acc.TermsDays != 60 || acc.EffectiveLimitPaise != 500000 {
		t.Fatalf("set account: %d %s", r.status, r.body)
	}
	if d := f.authedJSON(t, http.MethodPut, path, owner.AccessToken, set); d.status != http.StatusConflict || errorCode(t, d.body) != "version_conflict" {
		t.Errorf("stale version: %d %s", d.status, d.body)
	}
	set.ExpectedVersion, set.Reason = 1, ""
	if d := f.authedJSON(t, http.MethodPut, path, owner.AccessToken, set); d.status != http.StatusUnprocessableEntity {
		t.Errorf("no reason: %d %s", d.status, d.body)
	}
	// a sales executive does not change terms and limits; and a customer that is not theirs is not found
	set.Reason = "x"
	if d := f.authedJSON(t, http.MethodPut, path, repTok, set); d.status != http.StatusForbidden {
		t.Errorf("rep set: %d %s, want 403", d.status, d.body)
	}
	if d := f.authedJSON(t, http.MethodGet, path, repTok, nil); d.status != http.StatusNotFound {
		t.Errorf("rep reads a customer that is not theirs: %d %s, want 404", d.status, d.body)
	}
	// a lead that is not the company's is the 404 of a lead that does not exist
	if d := f.authedJSON(t, http.MethodGet, "/api/v1/orders/customer-accounts/"+uuid.NewString(), owner.AccessToken, nil); d.status != http.StatusNotFound {
		t.Errorf("unknown lead: %d %s", d.status, d.body)
	}
	// another company cannot read it
	other := f.registerAndLogin(t, "custacct-other")
	if d := f.authedJSON(t, http.MethodGet, path, other.AccessToken, nil); d.status != http.StatusNotFound {
		t.Errorf("another company: %d %s, want 404", d.status, d.body)
	}

	// RCV-I12: the Customers list holds the account the owner set; a rep whose scope holds no such
	// customer sees an empty page; another company sees nothing of it
	listOf := func(tok string) ordersports.ListCustomerAccountsResponse {
		t.Helper()
		l := f.authedJSON(t, http.MethodGet, "/api/v1/orders/customer-accounts", tok, nil)
		var page ordersports.ListCustomerAccountsResponse
		if l.status != http.StatusOK || json.Unmarshal(l.body, &page) != nil {
			t.Fatalf("list customer accounts: %d %s", l.status, l.body)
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

func TestE2E_BankAccountsAndDepositSlips_MakeDepositClear(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	startOrderEventStack(t, f.Pool) // the cheque token: the order takes the cleared cheque by event
	owner := f.registerAndLogin(t, "slips")
	lead := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, orderID := f.quoteAndOrder(t, owner.AccessToken, lead)
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.loginToken(t, rep.email, rep.password)

	// the company's bank accounts: the number is write-only, a rep neither reads nor adds one
	bank := companysettingsports.BankAccountRequest{Name: "HDFC current", Bank: "HDFC Bank", Branch: "Andheri", IFSC: "HDFC0000123", AccountNumber: "50100012345678"}
	r := f.authedJSON(t, http.MethodPost, "/api/v1/company/bank-accounts", owner.AccessToken, bank)
	var acct companysettingsports.BankAccountDto
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &acct) != nil || acct.AccountNumberMasked != "****5678" || !acct.Active {
		t.Fatalf("add bank account: %d %s", r.status, r.body)
	}
	bad := bank
	bad.IFSC = "nope"
	if d := f.authedJSON(t, http.MethodPost, "/api/v1/company/bank-accounts", owner.AccessToken, bad); d.status != http.StatusUnprocessableEntity {
		t.Errorf("bad ifsc: %d %s", d.status, d.body)
	}
	if d := f.authedJSON(t, http.MethodPost, "/api/v1/company/bank-accounts", repTok, bank); d.status != http.StatusForbidden {
		t.Errorf("rep adds: %d %s", d.status, d.body)
	}
	if d := f.authedJSON(t, http.MethodGet, "/api/v1/company/bank-accounts", repTok, nil); d.status != http.StatusForbidden {
		t.Errorf("rep reads: %d %s", d.status, d.body)
	}
	l := f.authedJSON(t, http.MethodGet, "/api/v1/company/bank-accounts", owner.AccessToken, nil)
	var list companysettingsports.ListBankAccountsResponse
	if l.status != http.StatusOK || json.Unmarshal(l.body, &list) != nil || len(list.Items) != 1 || list.Items[0].ID != acct.ID || list.HasMore {
		t.Fatalf("list accounts: %d %s", l.status, l.body)
	}

	// a cheque in hand, then a slip for it
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	cr := f.authedJSON(t, http.MethodPost, "/api/v1/orders/cheques", owner.AccessToken, ordersports.RecordChequeRequest{
		CustomerLeadID: lead, Number: "004601", DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", AmountPaise: 100000,
		ChequeDate: day, ReceivedOn: day, Allocations: []ordersports.ChequeAllocationDto{{OrderID: orderID, AmountPaise: 60000}},
	})
	var chq ordersports.ChequeDto
	if cr.status != http.StatusCreated || json.Unmarshal(cr.body, &chq) != nil {
		t.Fatalf("log cheque: %d %s", cr.status, cr.body)
	}
	if d := f.authedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", repTok, ordersports.CreateDepositSlipRequest{BankAccountID: acct.ID, ChequeIDs: []string{chq.ID}}); d.status != http.StatusForbidden {
		t.Errorf("rep makes a slip: %d %s", d.status, d.body)
	}
	if d := f.authedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", owner.AccessToken, ordersports.CreateDepositSlipRequest{BankAccountID: uuid.NewString(), ChequeIDs: []string{chq.ID}}); d.status != http.StatusUnprocessableEntity || errorCode(t, d.body) != "bank_account_not_found" {
		t.Errorf("unknown bank account: %d %s", d.status, d.body)
	}
	sr := f.authedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", owner.AccessToken, ordersports.CreateDepositSlipRequest{BankAccountID: acct.ID, ChequeIDs: []string{chq.ID}})
	var slip ordersports.DepositSlipDto
	if sr.status != http.StatusCreated || json.Unmarshal(sr.body, &slip) != nil || slip.NumberDisplay != "DS-0001" || slip.State != "draft" || slip.ChequeCount != 1 || slip.TotalPaise != 100000 {
		t.Fatalf("make slip: %d %s", sr.status, sr.body)
	}
	if d := f.authedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", owner.AccessToken, ordersports.CreateDepositSlipRequest{BankAccountID: acct.ID, ChequeIDs: []string{chq.ID}}); d.status != http.StatusConflict || errorCode(t, d.body) != "cheque_on_open_slip" {
		t.Errorf("a cheque on two open slips: %d %s", d.status, d.body)
	}
	// the cheque goes to the bank with its slip, never alone: the refusal names the slip (RCV-I6)
	alone := f.authedJSON(t, http.MethodPost, "/api/v1/orders/cheques/"+chq.ID+"/deposits", owner.AccessToken, nil)
	var onSlip ordersports.ChequeOnOpenSlipProblem
	if alone.status != http.StatusConflict || json.Unmarshal(alone.body, &onSlip) != nil || onSlip.Error != "cheque_on_open_slip" || onSlip.SlipNumber != "DS-0001" {
		t.Errorf("deposit a cheque of a draft slip alone: %d %s", alone.status, alone.body)
	}
	// an empty slip is refused (RCV-I17)
	if d := f.authedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", owner.AccessToken, ordersports.CreateDepositSlipRequest{BankAccountID: acct.ID, ChequeIDs: []string{}}); d.status != http.StatusUnprocessableEntity {
		t.Errorf("an empty slip: %d %s", d.status, d.body)
	}
	base := "/api/v1/orders/deposit-slips/" + slip.ID
	if d := f.authedJSON(t, http.MethodGet, base, owner.AccessToken, nil); d.status != http.StatusOK || json.Unmarshal(d.body, &slip) != nil || len(slip.Cheques) != 1 || slip.Cheques[0].Number != "004601" {
		t.Fatalf("slip detail: %d %s", d.status, d.body)
	}

	// deposit the slip: every cheque on it goes to the bank
	r = f.authedJSON(t, http.MethodPost, base+"/deposits", owner.AccessToken, nil)
	if r.status != http.StatusOK || json.Unmarshal(r.body, &slip) != nil || slip.State != "deposited" || slip.DepositOn == nil {
		t.Fatalf("deposit slip: %d %s", r.status, r.body)
	}
	if d := f.authedJSON(t, http.MethodPost, base+"/deposits", owner.AccessToken, nil); d.status != http.StatusConflict || errorCode(t, d.body) != "deposit_slip_not_draft" {
		t.Errorf("deposit twice: %d %s", d.status, d.body)
	}
	cg := f.authedJSON(t, http.MethodGet, "/api/v1/orders/cheques/"+chq.ID, owner.AccessToken, nil)
	if cg.status != http.StatusOK || json.Unmarshal(cg.body, &chq) != nil || chq.State != "deposited" {
		t.Fatalf("cheque after the slip is deposited: %d %s", cg.status, cg.body)
	}
	// clear the slip: the cheque becomes money
	if d := f.authedJSON(t, http.MethodPost, base+"/clearances", owner.AccessToken, ordersports.DepositSlipDayRequest{ExceptChequeIDs: []string{uuid.NewString()}}); d.status != http.StatusUnprocessableEntity || errorCode(t, d.body) != "except_cheque_not_on_slip" {
		t.Errorf("excepting a cheque that is not on the slip: %d %s", d.status, d.body)
	}
	if d := f.authedJSON(t, http.MethodPost, base+"/clearances", owner.AccessToken, nil); d.status != http.StatusOK {
		t.Fatalf("clear slip: %d %s", d.status, d.body)
	}
	cg = f.authedJSON(t, http.MethodGet, "/api/v1/orders/cheques/"+chq.ID, owner.AccessToken, nil)
	if cg.status != http.StatusOK || json.Unmarshal(cg.body, &chq) != nil || chq.State != "cleared" {
		t.Fatalf("cheque after the slip clears: %d %s", cg.status, cg.body)
	}
	pr := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID+"/payments", owner.AccessToken, nil)
	var pays ordersports.ListPaymentsResponse
	if pr.status != http.StatusOK || json.Unmarshal(pr.body, &pays) != nil || len(pays.Payments) != 1 || pays.Payments[0].Kind != "full" || pays.Payments[0].AmountPaise != 60000 {
		t.Fatalf("payments after clearance: %d %s (a cleared cheque line is a full payment)", pr.status, pr.body)
	}
	// the order had no token: it takes the cleared line as its token by event, in its own transaction
	waitFor(t, "the order takes the cleared cheque as its token", func() bool {
		var ord ordersports.OrderDto
		od := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID, owner.AccessToken, nil)
		return od.status == http.StatusOK && json.Unmarshal(od.body, &ord) == nil && ord.State == "token_paid"
	})

	// the slip list
	sl := f.authedJSON(t, http.MethodGet, "/api/v1/orders/deposit-slips", owner.AccessToken, nil)
	var slips ordersports.ListDepositSlipsResponse
	if sl.status != http.StatusOK || json.Unmarshal(sl.body, &slips) != nil || len(slips.Items) != 1 || slips.Items[0].ChequeCount != 1 {
		t.Errorf("slip list: %d %s", sl.status, sl.body)
	}
	// another company cannot reach it
	other := f.registerAndLogin(t, "slips-other")
	if d := f.authedJSON(t, http.MethodGet, base, other.AccessToken, nil); d.status != http.StatusNotFound || errorCode(t, d.body) != "deposit_slip_not_found" {
		t.Errorf("another company reads the slip: %d %s", d.status, d.body)
	}
}
