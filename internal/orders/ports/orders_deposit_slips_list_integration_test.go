//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// GET /api/v1/orders/deposit-slips in the shared list grammar (ADR 0089): filtered by bank account, state, the day the
// slip was made and its number.

package ports_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestHTTP_DepositSlip_ListFilters(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	f, owner := w.F, w.Owner.AccessToken
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	bank := func(name, number string) string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/company/bank-accounts", owner, companysettingsports.BankAccountRequest{
			Name: name, Bank: "HDFC Bank", Branch: "Andheri", IFSC: "HDFC0000123", AccountNumber: number,
		})
		var a companysettingsports.BankAccountDto
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &a) != nil {
			t.Fatalf("bank account: %d %s", r.Status, r.Body)
		}
		return a.ID
	}
	current, savings := bank("Current", "50100012345678"), bank("Savings", "50100087654321")
	slip := func(account, chequeNumber string) ordersports.DepositSlipDto {
		t.Helper()
		logged := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", owner, ordersports.RecordChequeRequest{
			CustomerLeadID: w.Customer, Number: chequeNumber, DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos",
			AmountPaise: 25000, ChequeDate: day, ReceivedOn: day,
		})
		var c ordersports.ChequeDto
		if logged.Status != http.StatusCreated || json.Unmarshal(logged.Body, &c) != nil {
			t.Fatalf("cheque: %d %s", logged.Status, logged.Body)
		}
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", owner,
			ordersports.CreateDepositSlipRequest{BankAccountID: account, ChequeIDs: []string{c.ID}})
		var s ordersports.DepositSlipDto
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &s) != nil {
			t.Fatalf("slip: %d %s", r.Status, r.Body)
		}
		time.Sleep(5 * time.Millisecond) // arch-test:wait-justified — created_at must differ between rows; the order of the list is the assertion
		return s
	}
	first := slip(current, "004701")
	second := slip(savings, "004702")
	third := slip(current, "004703")
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips/"+first.ID+"/deposits", owner, nil); r.Status != http.StatusOK {
		t.Fatalf("deposit: %d %s", r.Status, r.Body)
	}

	read := func(qs string) ([]string, ordersports.ListDepositSlipsResponse) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/deposit-slips"+qs, owner, nil)
		var page ordersports.ListDepositSlipsResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
			t.Fatalf("%s: %d %s", qs, r.Status, r.Body)
		}
		got := []string{}
		for _, s := range page.Items {
			got = append(got, s.ID)
		}
		return got, page
	}
	want := func(qs string, ids ...string) {
		t.Helper()
		if got, _ := read(qs); !slices.Equal(got, ids) {
			t.Errorf("%s: %v, want %v", qs, got, ids)
		}
	}

	ids, page := read("")
	if !slices.Equal(ids, []string{third.ID, second.ID, first.ID}) || page.Sort != "date:desc" {
		t.Errorf("default: %v sorted %q", ids, page.Sort)
	}
	firstPage, p1 := read("?page_size=2")
	rest, _ := read("?page_size=2&cursor=" + url.QueryEscape(p1.NextCursor))
	if paged := slices.Concat(firstPage, rest); !slices.Equal(paged, ids) {
		t.Errorf("paged: %v, want %v", paged, ids)
	}
	want("?bank_account="+current, third.ID, first.ID)
	want("?bank_account="+current+"&bank_account="+savings, third.ID, second.ID, first.ID)
	want("?state=draft", third.ID, second.ID)
	want("?state=deposited&bank_account=" + savings)
	want("?state=draft&state=deposited", third.ID, second.ID, first.ID)
	want("?number="+url.QueryEscape(second.NumberDisplay), second.ID)
	ist := time.Now().UTC().Add(330 * time.Minute) // the company's default business day
	want("?date_from="+ist.Format(time.DateOnly), third.ID, second.ID, first.ID)
	want("?date_to=" + ist.AddDate(0, 0, -1).Format(time.DateOnly))

	for qs, code := range map[string]string{
		"?sort=amount:desc": "invalid_sort", "?state=void": "invalid_filter", "?bank_account=x": "invalid_filter",
		"?number=abc": "invalid_filter", "?date_from=yesterday": "invalid_date_from",
		"?date_from=2026-02-02&date_to=2026-01-01": "invalid_date_range",
	} {
		if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/deposit-slips"+qs, owner, nil); r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != code {
			t.Errorf("%s: %d %s, want %s", qs, r.Status, r.Body, code)
		}
	}
}
