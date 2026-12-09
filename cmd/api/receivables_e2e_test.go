//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// The receivables surface over HTTP (backlog receivables): an invoice carries its due date from
// the company's terms, the list ages it on the business date, an extension is a gated, reasoned,
// history-keeping act, and a reminder is logged.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestE2E_Receivables_DueDateStatusExtendRemind(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "recv")
	ordersInvoicedOrder(t, f, owner.AccessToken)

	list := func(q string) ordersports.ListReceivablesResponse {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/receivables"+q, owner.AccessToken, nil)
		var l ordersports.ListReceivablesResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &l) != nil {
			t.Fatalf("list receivables %q: %d %s", q, r.status, r.body)
		}
		return l
	}
	l := list("")
	if len(l.Items) != 1 {
		t.Fatalf("receivables = %d, want 1", len(l.Items))
	}
	rec := l.Items[0]
	// the default terms are 30 days: due a month after issue, so not yet due and in no ageing bucket past zero
	if rec.Status != "not_due" || rec.Bucket != "not_due" || rec.DaysPastDue != 0 || rec.OutstandingPaise != 81200 { // 106200 billed less the 25000 token the order was confirmed on
		t.Fatalf("receivable = %+v", rec)
	}
	due, err := time.Parse(time.DateOnly, rec.DueOn)
	if err != nil || due.Before(time.Now().UTC().AddDate(0, 0, 28)) || due.After(time.Now().UTC().AddDate(0, 0, 32)) {
		t.Fatalf("due_on = %q, want about 30 days ahead", rec.DueOn)
	}
	if n := len(list("?status=overdue").Items); n != 0 {
		t.Errorf("overdue = %d, want 0", n)
	}
	if n := len(list("?status=not_due").Items); n != 1 {
		t.Errorf("not_due = %d, want 1", n)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/receivables?bucket=forever", owner.AccessToken, nil); r.status != http.StatusBadRequest || errorCode(t, r.body) != "invalid_bucket_filter" {
		t.Errorf("bad bucket: %d %s", r.status, r.body)
	}

	// extension: gated, reasoned, answered with the receivable
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.loginToken(t, rep.email, rep.password)
	path := "/api/v1/orders/invoices/" + *rec.InvoiceID
	newDue := time.Now().UTC().AddDate(0, 0, 60).Format(time.DateOnly)
	if r := f.authedJSON(t, http.MethodPost, path+"/due-date-changes", repTok, ordersports.ChangeDueDateRequest{DueOn: newDue, Reason: "x"}); r.status != http.StatusForbidden {
		t.Errorf("rep extension: %d %s, want 403", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, path+"/due-date-changes", owner.AccessToken, ordersports.ChangeDueDateRequest{DueOn: newDue}); r.status != http.StatusUnprocessableEntity || errorCode(t, r.body) != "receivable_invalid" {
		t.Errorf("extension without a reason: %d %s", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, path+"/due-date-changes", owner.AccessToken, ordersports.ChangeDueDateRequest{DueOn: "next friday", Reason: "x"}); r.status != http.StatusBadRequest || errorCode(t, r.body) != "invalid_due_on" {
		t.Errorf("bad date: %d %s", r.status, r.body)
	}
	r := f.authedJSON(t, http.MethodPost, path+"/due-date-changes", owner.AccessToken, ordersports.ChangeDueDateRequest{DueOn: newDue, Reason: "customer asked"})
	var moved ordersports.ReceivableDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &moved) != nil || moved.DueOn != newDue {
		t.Fatalf("extension: %d %s", r.status, r.body)
	}

	// reminder: logged, stamps the receivable, and shows in the detail
	r = f.authedJSON(t, http.MethodPost, path+"/reminders", owner.AccessToken, ordersports.LogReminderRequest{Channel: "whatsapp", Note: "sent link"})
	if r.status != http.StatusCreated {
		t.Fatalf("reminder: %d %s", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, path+"/reminders", owner.AccessToken, ordersports.LogReminderRequest{Channel: "pigeon"}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("unknown channel: %d %s", r.status, r.body)
	}
	r = f.authedJSON(t, http.MethodGet, "/api/v1/orders/receivables/"+*rec.InvoiceID, owner.AccessToken, nil)
	var detail ordersports.ReceivableDetailDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &detail) != nil || len(detail.Reminders) != 1 || detail.LastRemindedAt == nil {
		t.Fatalf("detail: %d %s", r.status, r.body)
	}

	// an unknown invoice is a 404 on every route
	for _, p := range []string{path + "/due-date-changes", path + "/reminders"} {
		unknown := "/api/v1/orders/invoices/" + uuid.NewString() + p[len(path):]
		if r := f.authedJSON(t, http.MethodPost, unknown, owner.AccessToken, ordersports.ChangeDueDateRequest{DueOn: newDue, Reason: "x"}); r.status != http.StatusNotFound || errorCode(t, r.body) != "receivable_not_found" {
			t.Errorf("unknown invoice %s: %d %s", unknown, r.status, r.body)
		}
	}
}
