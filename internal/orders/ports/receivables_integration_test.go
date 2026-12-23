//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// The receivables surface over HTTP (backlog receivables): an invoice carries its due date from
// the company's terms, the list ages it on the business date, an extension is a gated, reasoned,
// history-keeping act, and a reminder is logged.

package ports_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestHTTP_Receivables_DueDateStatusExtendRemind(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "recv")
	hosttest.OrdersInvoicedOrder(t, f, owner.AccessToken)

	list := func(q string) ordersports.ListReceivablesResponse {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/receivables"+q, owner.AccessToken, nil)
		var l ordersports.ListReceivablesResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &l) != nil {
			t.Fatalf("list receivables %q: %d %s", q, r.Status, r.Body)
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
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/receivables?bucket=forever", owner.AccessToken, nil); r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != "invalid_bucket_filter" {
		t.Errorf("bad bucket: %d %s", r.Status, r.Body)
	}

	// extension: gated, reasoned, answered with the receivable
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.LoginToken(t, rep.Email, rep.Password)
	path := "/api/v1/orders/invoices/" + *rec.InvoiceID
	newDue := time.Now().UTC().AddDate(0, 0, 60).Format(time.DateOnly)
	if r := f.AuthedJSON(t, http.MethodPost, path+"/due-date-changes", repTok, ordersports.ChangeDueDateRequest{DueOn: newDue, Reason: "x"}); r.Status != http.StatusForbidden {
		t.Errorf("rep extension: %d %s, want 403", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, path+"/due-date-changes", owner.AccessToken, ordersports.ChangeDueDateRequest{DueOn: newDue}); r.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, r.Body) != "receivable_invalid" {
		t.Errorf("extension without a reason: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, path+"/due-date-changes", owner.AccessToken, ordersports.ChangeDueDateRequest{DueOn: "next friday", Reason: "x"}); r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != "invalid_due_on" {
		t.Errorf("bad date: %d %s", r.Status, r.Body)
	}
	r := f.AuthedJSON(t, http.MethodPost, path+"/due-date-changes", owner.AccessToken, ordersports.ChangeDueDateRequest{DueOn: newDue, Reason: "customer asked"})
	var moved ordersports.ReceivableDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &moved) != nil || moved.DueOn != newDue {
		t.Fatalf("extension: %d %s", r.Status, r.Body)
	}

	// reminder: logged, stamps the receivable, and shows in the detail
	r = f.AuthedJSON(t, http.MethodPost, path+"/reminders", owner.AccessToken, ordersports.LogReminderRequest{Channel: "whatsapp", Note: "sent link"})
	if r.Status != http.StatusCreated {
		t.Fatalf("reminder: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, path+"/reminders", owner.AccessToken, ordersports.LogReminderRequest{Channel: "pigeon"}); r.Status != http.StatusUnprocessableEntity {
		t.Errorf("unknown channel: %d %s", r.Status, r.Body)
	}
	r = f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/receivables/"+*rec.InvoiceID, owner.AccessToken, nil)
	var detail ordersports.ReceivableDetailDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &detail) != nil || len(detail.Reminders) != 1 || detail.LastRemindedAt == nil {
		t.Fatalf("detail: %d %s", r.Status, r.Body)
	}

	// an unknown invoice is a 404 on every route
	for _, p := range []string{path + "/due-date-changes", path + "/reminders"} {
		unknown := "/api/v1/orders/invoices/" + uuid.NewString() + p[len(path):]
		if r := f.AuthedJSON(t, http.MethodPost, unknown, owner.AccessToken, ordersports.ChangeDueDateRequest{DueOn: newDue, Reason: "x"}); r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "receivable_not_found" {
			t.Errorf("unknown invoice %s: %d %s", unknown, r.Status, r.Body)
		}
	}
}

// The Due list's sorts and filters over HTTP: the applied sort is named, each filter narrows, a bad value is 400 and a
// cursor belongs to its sort.
func TestHTTP_Due_FiltersAndSorts(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "duelist")
	hosttest.OrdersInvoicedOrder(t, f, owner.AccessToken)

	read := func(qs string) ordersports.ListReceivablesResponse {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/receivables"+qs, owner.AccessToken, nil)
		var l ordersports.ListReceivablesResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &l) != nil {
			t.Fatalf("list receivables %q: %d %s", qs, r.Status, r.Body)
		}
		return l
	}
	l := read("")
	if l.Sort != "due:asc" || len(l.Items) != 1 {
		t.Fatalf("default list = %+v", l)
	}
	for _, sort := range []string{"due:asc", "outstanding:desc", "outstanding:asc", "issued:desc"} {
		if got := read("?sort=" + sort); got.Sort != sort || len(got.Items) != 1 {
			t.Errorf("sort %s = %+v", sort, got)
		}
	}
	day := func(add int) string { return time.Now().UTC().AddDate(0, 0, add).Format(time.DateOnly) }
	number := l.Items[0].InvoiceNumber
	for qs, want := range map[string]int{
		"?outstanding_min=81200&outstanding_max=81200":  1,
		"?outstanding_min=81201":                        0,
		"?outstanding_max=81199&sort=outstanding:desc":  0,
		"?issued_from=" + day(-2) + "&sort=issued:desc": 1,
		"?issued_to=" + day(-3):                         0,
		"?number=" + strings.ToLower(number[:3]):        1,
		"?number=nothing":                               0,
		"?cheque_in_hand=true":                          0,
		"?cheque_in_hand=false":                         1,
		"?owner=" + uuid.NewString():                    0,
		"?bucket=not_due&sort=outstanding:asc":          1,
	} {
		if got := len(read(qs).Items); got != want {
			t.Errorf("%s: %d rows, want %d", qs, got, want)
		}
	}
	for qs, code := range map[string]string{
		"?sort=billed:desc":                     "invalid_sort",
		"?outstanding_min=2&outstanding_max=1":  "invalid_outstanding_range",
		"?issued_from=yesterday":                "invalid_issued_from",
		"?sort=issued:desc&cursor=not-a-cursor": "invalid_cursor",
		"?cheque_in_hand=perhaps":               "invalid_filter",
	} {
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/receivables"+qs, owner.AccessToken, nil)
		if r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != code {
			t.Errorf("%s: %d %s, want 400 %s", qs, r.Status, r.Body, code)
		}
	}
}
