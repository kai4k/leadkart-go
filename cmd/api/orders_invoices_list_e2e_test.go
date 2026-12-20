//go:build integration

// arch-test:no-timeout-needed — test bounded by the go test binary timeout.
// arch-test:raw-sql-justified — the customer is assigned by a direct update: the list reads scope from the assignee.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// The invoices list (design 1.12): one row per issued invoice, filtered by status, number, customer and issue date, and
// the single read by id behind a row. An own-scope rep sees neither another rep's row nor its document.
func TestE2E_InvoicesList(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "invlist")
	ordersInvoicedOrder(t, f, owner.AccessToken)
	ordersInvoicedOrder(t, f, owner.AccessToken)

	const base = "/api/v1/orders/invoices"
	read := func(tok, qs string) ordersports.ListInvoicesResponse {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, base+qs, tok, nil)
		var out ordersports.ListInvoicesResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("list %q: %d %s", qs, r.status, r.body)
		}
		return out
	}

	all := read(owner.AccessToken, "")
	if len(all.Items) != 2 || all.HasMore || all.Sort != "issued_at:desc" {
		t.Fatalf("list: %+v", all)
	}
	newest, oldest := all.Items[0], all.Items[1]
	if newest.IssuedAt.Before(oldest.IssuedAt) {
		t.Fatalf("newest first: %v then %v", newest.IssuedAt, oldest.IssuedAt)
	}
	if newest.ID == "" || newest.NumberDisplay == "" || newest.OrderID == "" || newest.CustomerLeadID == "" ||
		newest.CustomerName == "" || newest.DueOn == "" || newest.Status != "open" ||
		newest.GrandTotalPaise <= 0 || newest.OutstandingPaise <= 0 || newest.OutstandingPaise > newest.GrandTotalPaise {
		t.Fatalf("row: %+v", newest)
	}

	// The row owes what the receivables read says it owes: the fixture order took an advance.
	rcv := f.authedJSON(t, http.MethodGet, "/api/v1/orders/receivables", owner.AccessToken, nil)
	var owed ordersports.ListReceivablesResponse
	if rcv.status != http.StatusOK || json.Unmarshal(rcv.body, &owed) != nil || len(owed.Items) != 2 {
		t.Fatalf("receivables: %d %s", rcv.status, rcv.body)
	}
	for _, o := range owed.Items {
		for _, row := range all.Items {
			if o.InvoiceID != nil && *o.InvoiceID == row.ID && o.OutstandingPaise != row.OutstandingPaise {
				t.Errorf("invoice %s: list owes %d, receivables %d", row.ID, row.OutstandingPaise, o.OutstandingPaise)
			}
		}
	}

	day := func(add int) string { return newest.IssuedAt.AddDate(0, 0, add).Format(time.DateOnly) }
	for qs, want := range map[string]int{
		"?status=open":      2,
		"?status=overdue":   0,
		"?status=paid":      0,
		"?status=cancelled": 0,
		"?number=" + url.QueryEscape(newest.NumberDisplay): 1,
		"?number=999999": 0,
		"?customer=" + url.QueryEscape(newest.CustomerName):            -1,
		"?customer=nobody+at+all":                                      0,
		"?customer_lead_id=" + newest.CustomerLeadID:                   -1,
		"?customer_lead_id=" + uuid.NewString():                        0,
		"?issued_from=" + day(-2) + "&issued_to=" + day(1):             2,
		"?issued_from=" + day(2):                                       0,
		"?status=open&number=" + url.QueryEscape(newest.NumberDisplay): 1,
		"?status=paid&customer_lead_id=" + newest.CustomerLeadID:       0,
	} {
		got := len(read(owner.AccessToken, qs).Items)
		if want == -1 && got == 0 || want >= 0 && got != want {
			t.Errorf("%s: %d rows, want %d", qs, got, want)
		}
	}
	for qs, code := range map[string]string{
		"?sort=total:desc":                      "invalid_sort",
		"?status=draft":                         "invalid_filter",
		"?issued_from=yesterday":                "invalid_issued_from",
		"?customer=ab":                          "customer_query_too_short",
		"?customer=abc&number=1":                "invalid_filter",
		"?customer_lead_id=nope":                "invalid_customer_lead_id",
		"?sort=issued_at:desc&cursor=not-a-one": "invalid_cursor",
	} {
		r := f.authedJSON(t, http.MethodGet, base+qs, owner.AccessToken, nil)
		if r.status != http.StatusBadRequest || errorCode(t, r.body) != code {
			t.Errorf("%s: %d %s, want 400 %s", qs, r.status, r.body, code)
		}
	}

	// One row a page, both directions: the second page continues where the first stopped.
	for dir, want := range map[string][]string{"desc": {newest.ID, oldest.ID}, "asc": {oldest.ID, newest.ID}} {
		qs := "?page_size=1&sort=issued_at:" + dir
		p1 := read(owner.AccessToken, qs)
		if len(p1.Items) != 1 || !p1.HasMore || p1.NextCursor == "" || p1.Items[0].ID != want[0] {
			t.Fatalf("%s page 1: %+v", dir, p1)
		}
		p2 := read(owner.AccessToken, qs+"&cursor="+url.QueryEscape(p1.NextCursor))
		if len(p2.Items) != 1 || p2.HasMore || p2.Items[0].ID != want[1] {
			t.Fatalf("%s page 2: %+v", dir, p2)
		}
	}

	one := f.authedJSON(t, http.MethodGet, base+"/"+newest.ID, owner.AccessToken, nil)
	var doc struct {
		ID string `json:"id"`
	}
	if one.status != http.StatusOK || json.Unmarshal(one.body, &doc) != nil || doc.ID != newest.ID {
		t.Fatalf("read one: %d %s", one.status, one.body)
	}
	if r := f.authedJSON(t, http.MethodGet, base+"/"+uuid.NewString(), owner.AccessToken, nil); r.status != http.StatusNotFound || errorCode(t, r.body) != "invoice_not_found" {
		t.Errorf("unknown invoice: %d %s", r.status, r.body)
	}

	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.loginToken(t, rep.email, rep.password)
	if got := read(repTok, ""); len(got.Items) != 0 {
		t.Errorf("rep lists another rep's invoices: %+v", got.Items)
	}
	if r := f.authedJSON(t, http.MethodGet, base+"/"+newest.ID, repTok, nil); r.status != http.StatusNotFound || errorCode(t, r.body) != "invoice_not_found" {
		t.Errorf("rep reads another rep's invoice: %d %s", r.status, r.body)
	}
}

// Each status filter answers its own invoice and no other: one paid in full, one cancelled, one past its due date and
// one due today, which is still open.
func TestE2E_InvoicesListStatusRows(t *testing.T) {
	var ahead atomic.Int64
	f := newE2EFixtureOnBusinessClock(t, func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) })
	owner := f.registerAndLogin(t, "invstatus")
	tok := owner.AccessToken

	issue := func() (orderPath, invoiceID string) {
		t.Helper()
		orderPath = ordersInvoicedOrder(t, f, tok)
		r := f.authedJSON(t, http.MethodGet, orderPath+"/invoice", tok, nil)
		var inv ordersports.InvoiceDto
		if r.status != http.StatusOK || json.Unmarshal(r.body, &inv) != nil || inv.ID == "" {
			t.Fatalf("read the invoice: %d %s", r.status, r.body)
		}
		return orderPath, inv.ID
	}
	_, paidID := issue()
	cancelledPath, cancelledID := issue()
	_, overdueID := issue()
	_, openID := issue()

	owed := receivableOf(t, f, tok, paidID)
	recordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: owed.CustomerLeadID, AmountPaise: owed.OutstandingPaise, Method: "neft",
		Reference: "UTR-" + uuid.NewString(), Applications: []ordersports.ApplicationLineDto{{TargetKind: "invoice", TargetID: paidID, AmountPaise: owed.OutstandingPaise}}})
	if r := f.authedJSON(t, http.MethodPost, cancelledPath+"/cancel", tok,
		ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "keep_as_advance"}); r.status != http.StatusOK {
		t.Fatalf("cancel: %d %s", r.status, r.body)
	}

	// Two days on, by the app's clock: the invoices are dated before today, so a due date can lie in the past.
	billed, err := time.Parse(time.DateOnly, businessToday())
	if err != nil {
		t.Fatalf("today: %v", err)
	}
	ahead.Store(int64(48 * time.Hour))
	tok = f.loginToken(t, owner.Email, owner.Password)
	dueOn := func(invoiceID string, day time.Time) {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, "/api/v1/orders/invoices/"+invoiceID+"/due-date-changes", tok,
			ordersports.ChangeDueDateRequest{DueOn: day.Format(time.DateOnly), Reason: "agreed with the customer"})
		if r.status != http.StatusOK {
			t.Fatalf("set the due date: %d %s", r.status, r.body)
		}
	}
	dueOn(overdueID, billed.AddDate(0, 0, 1))
	dueOn(openID, billed.AddDate(0, 0, 2))

	list := func(status string) []ordersports.InvoiceRowDto {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/invoices?status="+status, tok, nil)
		var out ordersports.ListInvoicesResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("list %s: %d %s", status, r.status, r.body)
		}
		return out.Items
	}
	waitFor(t, "the cancellation note is written", func() bool { return len(list("cancelled")) == 1 })

	for _, want := range []struct {
		status, id string
		owes       bool
	}{
		{"paid", paidID, false},
		{"cancelled", cancelledID, false},
		{"overdue", overdueID, true},
		{"open", openID, true},
	} {
		got := list(want.status)
		if len(got) != 1 || got[0].ID != want.id || got[0].Status != want.status || (got[0].OutstandingPaise > 0) != want.owes || got[0].OutstandingPaise < 0 {
			t.Errorf("status=%s: %+v, want only invoice %s, owing=%t", want.status, got, want.id, want.owes)
		}
	}
}

// The invoice names the customer it billed as CRM had them at issue: a later edit of the lead changes neither read.
func TestInvoice_SnapshotSurvivesLaterEdits(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	tok := f.registerAndLogin(t, "invsnap").AccessToken
	orderPath := ordersConfirmedOrder(t, f, tok)
	leadID := readOrder(t, f, tok, strings.TrimPrefix(orderPath, "/api/v1/orders/orders/")).CustomerLeadID

	edit := func(name, gstin string) {
		t.Helper()
		r := f.authedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+leadID, tok, crmports.UpdateLeadRequest{ContactName: &name, GSTIN: &gstin})
		if r.status != http.StatusOK {
			t.Fatalf("edit the lead: %d %s", r.status, r.body)
		}
	}
	const billedName, billedGSTIN = "Billed Pharma", "29ABCPE1234F1Z5"
	edit(billedName, billedGSTIN)
	for _, step := range []struct {
		path string
		body any
	}{
		{"/pack", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100}},
		{"/invoice", nil},
	} {
		if r := f.authedJSON(t, http.MethodPost, orderPath+step.path, tok, step.body); r.status != http.StatusOK {
			t.Fatalf("%s: %d %s", step.path, r.status, r.body)
		}
	}
	edit("Renamed Pharma", "29ABCPE1234F2Z5")

	read := func(path string) ordersports.InvoiceDto {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, path, tok, nil)
		var inv ordersports.InvoiceDto
		if r.status != http.StatusOK || json.Unmarshal(r.body, &inv) != nil {
			t.Fatalf("read %s: %d %s", path, r.status, r.body)
		}
		return inv
	}
	byOrder := read(orderPath + "/invoice")
	for _, got := range []ordersports.InvoiceDto{byOrder, read("/api/v1/orders/invoices/" + byOrder.ID)} {
		if got.CustomerLeadID != leadID || got.Buyer != (ordersports.InvoiceBuyerDto{Name: billedName, GSTIN: billedGSTIN}) {
			t.Errorf("billed %s %+v, want lead %s as it was at issue", got.CustomerLeadID, got.Buyer, leadID)
		}
	}
}

// The cancelled filter reads its own statement: a page at a time it repeats and skips nothing, and it holds to the
// caller's lead scope, own or team.
func TestE2E_InvoicesListCancelledPagesAndScope(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "invcancel")
	member := func(prefix, roleName string) createdMember {
		t.Helper()
		m := f.createMember(t, owner, prefix)
		f.assignRole(t, owner.AccessToken, m.membershipID, f.roleIDByName(t, owner.AccessToken, roleName))
		return m
	}
	lead := member("lead", role.SystemRoles.Tenant.TeamLead)
	rep := member("rep", role.SystemRoles.Tenant.SalesExecutive)
	peer := member("peer", role.SystemRoles.Tenant.SalesExecutive)
	f.setManager(t, owner.AccessToken, rep.membershipID, lead.membershipID)

	// Oldest first. The peer's sits between the team's, so a team page has a row to leave out on the way.
	holders := []string{rep.membershipID, peer.membershipID, lead.membershipID, rep.membershipID}
	ids := make([]string, len(holders))
	for i, holder := range holders {
		orderPath := ordersInvoicedOrder(t, f, owner.AccessToken)
		r := f.authedJSON(t, http.MethodGet, orderPath+"/invoice", owner.AccessToken, nil)
		var inv ordersports.InvoiceDto
		if r.status != http.StatusOK || json.Unmarshal(r.body, &inv) != nil || inv.ID == "" {
			t.Fatalf("read the invoice: %d %s", r.status, r.body)
		}
		ids[i] = inv.ID
		if r := f.authedJSON(t, http.MethodPost, orderPath+"/cancel", owner.AccessToken,
			ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "keep_as_advance"}); r.status != http.StatusOK {
			t.Fatalf("cancel: %d %s", r.status, r.body)
		}
		if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), owner.TenantID, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE crm.crm_leads SET assignee_membership_id = $2::uuid, assigned_at = now() WHERE id = $1::uuid`,
				inv.CustomerLeadID, holder)
			return err
		}); err != nil {
			t.Fatalf("assign the customer: %v", err)
		}
	}

	walk := func(tok, dir string, size int) []string {
		t.Helper()
		qs := "?status=cancelled&sort=issued_at:" + dir + "&page_size=" + strconv.Itoa(size)
		var got []string
		cursor := ""
		for range len(ids) + 1 {
			r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/invoices"+qs+cursor, tok, nil)
			var page ordersports.ListInvoicesResponse
			if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil {
				t.Fatalf("list %s: %d %s", qs, r.status, r.body)
			}
			for _, row := range page.Items {
				got = append(got, row.ID)
			}
			if !page.HasMore {
				return got
			}
			cursor = "&cursor=" + url.QueryEscape(page.NextCursor)
		}
		t.Fatalf("list %s never ends: %v", qs, got)
		return nil
	}
	waitFor(t, "every cancellation note is written", func() bool { return len(walk(owner.AccessToken, "desc", 50)) == len(ids) })

	for _, c := range []struct {
		who, tok string
		want     []string // oldest first
	}{
		{"all", owner.AccessToken, ids},
		{"team", f.loginToken(t, lead.email, lead.password), []string{ids[0], ids[2], ids[3]}},
		{"own", f.loginToken(t, rep.email, rep.password), []string{ids[0], ids[3]}},
	} {
		newestFirst := slices.Clone(c.want)
		slices.Reverse(newestFirst)
		for dir, want := range map[string][]string{"asc": c.want, "desc": newestFirst} {
			for _, size := range []int{1, 2} {
				if got := walk(c.tok, dir, size); !slices.Equal(got, want) {
					t.Errorf("%s scope, %s, %d a page: %v, want %v", c.who, dir, size, got, want)
				}
			}
		}
	}
}
