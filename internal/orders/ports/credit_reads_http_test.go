package ports

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
)

// oneLead knows one lead, unassigned; every other id is no lead of the company.
type oneLead struct {
	unusedLeadSource
	id string
}

func (l oneLead) AssigneeOf(_ context.Context, _ tenancy.ID, lead string) (string, bool, error) {
	return "", lead == l.id, nil
}

// noDocuments holds no invoice and no opening.
type noDocuments struct{}

func (noDocuments) Balances(context.Context, tenant.ID, int, []creditapplication.DocRef) (map[creditapplication.DocRef]creditapplication.Balance, error) {
	return map[creditapplication.DocRef]creditapplication.Balance{}, nil
}

// creditRows is a customer's one application, numbered.
type creditRows struct{ row query.CreditApplicationRow }

func (c creditRows) ListCreditApplications(context.Context, tenant.ID, query.CreditApplicationFilter, pagination.Cursor, int) ([]query.CreditApplicationRow, error) {
	return []query.CreditApplicationRow{c.row}, nil
}

func (c creditRows) CreditDocumentNumbers(context.Context, tenant.ID, []query.CreditDocument) (map[query.CreditDocument]string, error) {
	return map[query.CreditDocument]string{{Kind: "receipt", ID: c.row.SourceID}: "RCT-0007", {Kind: "opening", ID: c.row.TargetID}: "OB-1"}, nil
}

func (c creditRows) CustomerCredits(context.Context, tenant.ID, string) ([]query.CustomerCredit, error) {
	return []query.CustomerCredit{
		{SourceKind: creditapplication.SourceReceipt, SourceID: c.row.SourceID, Number: "RCT-0007", Date: time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC),
			AvailablePaise: 400},
		{SourceKind: creditapplication.SourceOpening, SourceID: uuid.NewString(), Number: "OA-1", Date: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
			AvailablePaise: 250},
	}, nil
}

// noPolicy is read only for an invoice's credit, which the test holds none of.
type noPolicy struct{}

func (noPolicy) ReadPolicy(context.Context, tenant.ID) (commercepolicy.Versioned, error) {
	return commercepolicy.Versioned{}, errors.New("unexpected policy read")
}

// creditReadsApp serves the two credit reads over one customer, lead, with one application of a receipt's credit to an
// opening bill.
func creditReadsApp(lead string) (app.Application, creditRows) {
	rows := creditRows{row: query.CreditApplicationRow{ID: uuid.NewString(), PartyID: lead, SourceKind: creditapplication.SourceReceipt,
		SourceID: uuid.NewString(), TargetKind: creditapplication.TargetOpening, TargetID: uuid.NewString(), AmountPaise: 600,
		AppliedOn: time.Date(2026, 6, 3, 0, 0, 0, 0, time.UTC), CreatedAt: time.Date(2026, 6, 3, 9, 0, 0, 0, time.UTC),
		Author: creditapplication.Author{MembershipID: membership.ID(uuid.NewString())}}}
	leads := oneLead{id: lead}
	return app.Application{Leads: leads, LeadTeam: noTeam{}, Queries: app.Queries{
		ListCreditApplications: query.NewListCreditApplicationsHandler(rows, receipttest.NewFakeRepository(), noDocuments{}, leads),
		GetCustomerCredits:     query.NewGetCustomerCreditsHandler(rows, leads, query.WithPolicy(noPolicy{})),
	}}, rows
}

// Task 14: both credit reads need orders.payments.read (403 before the handler runs).
func TestOrdersHTTP_CreditReadsNeedPaymentsRead(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Orders
	for _, path := range []string{"/api/v1/orders/credit-applications?party_id=" + uuid.NewString(),
		"/api/v1/orders/customers/" + uuid.NewString() + "/credits"} {
		rec := routedAs(t, app.Application{}, tenant.ID(uuid.NewString()), []string{p.Payments.Record, p.Orders.Read, p.Orders.ReadAll}, http.MethodGet, path, "")
		require.Equal(t, http.StatusForbidden, rec.Code, "GET %s without payments.read: %s", path, rec.Body)
	}
}

// Task 14: the credit-application list takes exactly one filter (400 invalid_filter), each a UUID (400 invalid_id naming
// its parameter); the filter's customer, source or target not there is its own 404; a customer's list answers its
// page with the documents' numbers.
func TestOrdersHTTP_ListCreditApplications(t *testing.T) {
	t.Parallel()
	lead, tid := uuid.NewString(), tenant.ID(uuid.NewString())
	a, rows := creditReadsApp(lead)
	get := func(query string) (int, map[string]any) {
		rec := routedAs(t, a, tid, wholeCompany(), http.MethodGet, "/api/v1/orders/credit-applications"+query, "")
		var body map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "%s", rec.Body)
		return rec.Code, body
	}
	for _, q := range []string{"", "?party_id=" + lead + "&source_id=" + uuid.NewString(), "?source_id=" + uuid.NewString() + "&target_id=" + uuid.NewString()} {
		code, body := get(q)
		require.Equal(t, http.StatusBadRequest, code, "%q: %v", q, body)
		require.Equal(t, "invalid_filter", body["error"], "%q", q)
	}
	// the purchase list's contract (one list, one contract on both sides): 400 invalid_id, the same body
	for _, name := range []string{"party_id", "source_id", "target_id"} {
		rec := routedAs(t, a, tid, wholeCompany(), http.MethodGet, "/api/v1/orders/credit-applications?"+name+"=not-a-uuid", "")
		require.Equal(t, http.StatusBadRequest, rec.Code, "%s: %s", name, rec.Body)
		require.JSONEq(t, `{"type":"https://leadkart.api/errors/invalid_id","title":"Bad Request","status":400,"detail":"`+name+` must be a UUID",
			"error":"invalid_id","message":"`+name+` must be a UUID"}`, rec.Body.String(), name)
	}
	for q, want := range map[string]string{
		"?party_id=" + uuid.NewString():  "lead_not_found",
		"?source_id=" + uuid.NewString(): "credit_source_not_found",
		"?target_id=" + uuid.NewString(): "credit_target_not_found",
	} {
		code, body := get(q)
		require.Equal(t, http.StatusNotFound, code, "%q: %v", q, body)
		require.Equal(t, want, body["error"], "%q", q)
	}

	code, body := get("?party_id=" + lead)
	require.Equal(t, http.StatusOK, code, "%v", body)
	require.Equal(t, false, body["has_more"])
	r := rows.row
	require.Equal(t, []any{map[string]any{"id": r.ID, "party_id": lead, "source_kind": "receipt", "source_id": r.SourceID, "source_number": "RCT-0007",
		"target_kind": "opening", "target_id": r.TargetID, "target_number": "OB-1", "amount_paise": float64(600), "applied_on": "2026-06-03",
		"reason": "", "created_at": "2026-06-03T09:00:00Z", "created_by_membership_id": r.Author.MembershipID.String(), "created_by_support": false}},
		body["items"])
}

// Task 14: a customer's credits: 400 for an id that is no UUID, 404 lead_not_found for a customer not there, else each
// credit with its number and date, and their sum.
func TestOrdersHTTP_GetCustomerCredits(t *testing.T) {
	t.Parallel()
	lead, tid := uuid.NewString(), tenant.ID(uuid.NewString())
	a, rows := creditReadsApp(lead)
	get := func(id string) (int, map[string]any) {
		rec := routedAs(t, a, tid, wholeCompany(), http.MethodGet, "/api/v1/orders/customers/"+id+"/credits", "")
		var body map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "%s", rec.Body)
		return rec.Code, body
	}
	code, body := get("not-a-uuid")
	require.Equal(t, http.StatusBadRequest, code, "%v", body)
	require.Equal(t, "invalid_id", body["error"])
	code, body = get(uuid.NewString())
	require.Equal(t, http.StatusNotFound, code, "%v", body)
	require.Equal(t, "lead_not_found", body["error"])

	code, body = get(lead)
	require.Equal(t, http.StatusOK, code, "%v", body)
	require.EqualValues(t, 650, body["credit_to_apply_paise"])
	credits := body["credits"].([]any)
	require.Len(t, credits, 2)
	first, second := credits[0].(map[string]any), credits[1].(map[string]any)
	require.Equal(t, map[string]any{"source_kind": "opening", "source_id": first["source_id"], "number": "OA-1", "date": "2026-04-01",
		"available_paise": float64(250), "settling": false}, first, "oldest date first")
	require.Equal(t, map[string]any{"source_kind": "receipt", "source_id": rows.row.SourceID, "number": "RCT-0007", "date": "2026-06-02",
		"available_paise": float64(400), "settling": false}, second)
}
