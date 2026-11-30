package ports

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/decide"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// standard30 is a customer on 30-day standard terms.
type standard30 struct{}

func (standard30) StandardTerms(context.Context, tenant.ID, string) (int, error) { return 30, nil }

// inlineUoW runs the closure on the same context: the fakes have no transaction.
type inlineUoW struct{}

func (inlineUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

// Body ids (customer_lead_id, items[].product_id) are validated with the same
// canonical rule as path ids: a malformed one is a 400 before any command runs
// (it used to reach the database as a 500), a valid one reaches the command in
// canonical form, and an absent one is still the domain's 422.

type bodyIDWorld struct {
	tid  string
	repo *quotationtest.FakeRepository
	app  app.Application
}

func newBodyIDWorld() *bodyIDWorld {
	repo := quotationtest.NewFakeRepository()
	approvals := approvaltest.NewFakeRepository()
	catalog, policy := quotationtest.NewFakeCatalog(), quotationtest.Policy{}
	now := func() time.Time { return time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC) }
	return &bodyIDWorld{
		tid:  uuid.NewString(),
		repo: repo,
		app: app.Application{Leads: knownLeadSource{unusedLeadSource{}}, Commands: app.Commands{
			CreateQuotation: command.NewCreateQuotationHandler(inlineUoW{}, repo, documentnumbertest.NewFakeAllocator(), catalog, policy, quotationtest.SupplyStates{}, standard30{}, now, func() quotation.ID { return quotation.ID(uuid.NewString()) }),
			ReviseQuotation: command.NewReviseQuotationHandler(inlineUoW{}, repo, approvals, catalog, policy, quotationtest.SupplyStates{}, standard30{}, now),
		}, Queries: app.Queries{
			GetQuotation:      query.NewGetQuotationHandler(repo, unusedLeadSource{}),
			QuotationDiscount: query.NewQuotationDiscountHandler(query.NewApprovalReads(approvals, decide.New(noTeam{}, policy), noNames{})),
		}},
	}
}

// noTeam is a reporting tree where nobody reports to anybody.
type noTeam struct{}

func (noTeam) Subtree(_ context.Context, _ tenancy.ID, m string) ([]hierarchy.Node, error) {
	return []hierarchy.Node{{ID: m, Active: true}}, nil
}

// noNames names nobody.
type noNames struct{}

func (noNames) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

// knownLeadSource knows every lead id, for the create route that checks the lead exists (review G4
// M-1) even for a whole-company caller; every other lookup is the unused source's.
type knownLeadSource struct{ unusedLeadSource }

func (knownLeadSource) AssigneeOf(context.Context, tenancy.ID, string) (string, bool, error) {
	return "", true, nil
}

// unusedLeadSource backs a caller whose scope is the whole company, which never asks it anything.
type unusedLeadSource struct{}

func (unusedLeadSource) LeadIDsAssignedTo(context.Context, tenancy.ID, []string) ([]string, error) {
	return nil, errors.New("unexpected lead lookup: the test caller sees every quotation")
}

func (unusedLeadSource) AssigneeOf(context.Context, tenancy.ID, string) (string, bool, error) {
	return "", false, errors.New("unexpected lead lookup: the test caller sees every quotation")
}

func (w *bodyIDWorld) post(t *testing.T, h http.Handler, body string, pathID string) *httptest.ResponseRecorder {
	t.Helper()
	// quotations.read + read_all: a write answers the quotation body only to a caller who may GET it (ADR 0074, 0075)
	q := permission.IdentityPermissions.Orders.Quotations
	c := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: w.tid, TenantSlug: "acme", Permissions: []string{q.Read, q.ReadAll}}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(w.tid))
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body))
	if pathID != "" {
		r.SetPathValue("quotationId", pathID)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func quotationBody(lead, product string) string {
	return `{"customer_lead_id":"` + lead + `","items":[{"product_id":"` + product + `","quantity":2}]}`
}

// TestQuotationBody_AClientPriceIsRefused is the price-integrity guard: a line that carries its own
// price, MRP, GST rate, SKU or description is a 400 and nothing is stored; the prices of a stored
// line are the product master's, whatever the caller sent.
func TestQuotationBody_AClientPriceIsRefused(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	lead, product := uuid.NewString(), uuid.NewString()
	for field, extra := range map[string]string{
		"unit_sale_paise": `"unit_sale_paise":1`,
		"unit_mrp_paise":  `"unit_mrp_paise":999999`,
		"list_rate_paise": `"list_rate_paise":1`,
		"gst_rate_bps":    `"gst_rate_bps":0`,
		"sku":             `"sku":"FAKE"`,
		"description":     `"description":"free"`,
	} {
		w := newBodyIDWorld()
		body := `{"customer_lead_id":"` + lead + `","items":[{"product_id":"` + product + `","quantity":2,` + extra + `}]}`
		rec := w.post(t, handleCreateQuotation(log, w.app), body, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), field) {
			t.Errorf("create with %s: %d %s, want 400 naming the field", field, rec.Code, rec.Body.String())
		}
		if len(w.repo.Store) != 0 {
			t.Errorf("create with %s stored a quotation", field)
		}
	}

	w := newBodyIDWorld()
	if rec := w.post(t, handleCreateQuotation(log, w.app), quotationBody(lead, product), ""); rec.Code != http.StatusCreated {
		t.Fatalf("seed: %d %s", rec.Code, rec.Body.String())
	}
	var id quotation.ID
	for k := range w.repo.Store {
		id = k
	}
	rec := w.post(t, handleReviseQuotation(log, w.app), `{"items":[{"product_id":"`+product+`","quantity":1,"unit_sale_paise":1}]}`, id.String())
	if rec.Code != http.StatusBadRequest {
		t.Errorf("revise with a price: %d %s, want 400", rec.Code, rec.Body.String())
	}
	if n := len(w.repo.Store[id].Revisions()); n != 1 {
		t.Errorf("revise with a price appended a revision (%d)", n)
	}
	li := w.repo.Store[id].CurrentRevision().Items[0]
	want := quotationtest.DefaultPrice(product)
	if li.UnitSalePaise != want.DefaultSaleRatePaise || li.UnitMrpPaise != want.MrpPaise || li.GstRateBps != want.GstRateBps {
		t.Errorf("stored line %+v, want the catalogue's prices %+v", li, want)
	}
}

// TestQuotationBody_OneObjectOnly (APR-M14): the strict body is exactly one JSON object. A second
// object or stray text after it is a 400 and nothing is stored; whitespace after it is fine.
func TestQuotationBody_OneObjectOnly(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	lead, product := uuid.NewString(), uuid.NewString()
	for name, tail := range map[string]string{
		"a second object": `{"items":[{"product_id":"` + product + `","quantity":1,"unit_sale_paise":1}]}`,
		"stray text":      `x`,
		"a closing brace": `}`,
	} {
		w := newBodyIDWorld()
		rec := w.post(t, handleCreateQuotation(log, w.app), quotationBody(lead, product)+tail, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_body") {
			t.Errorf("create with %s after the body: %d %s, want 400 invalid_body", name, rec.Code, rec.Body.String())
		}
		if len(w.repo.Store) != 0 {
			t.Errorf("create with %s after the body stored a quotation", name)
		}
	}
	w := newBodyIDWorld()
	if rec := w.post(t, handleCreateQuotation(log, w.app), quotationBody(lead, product)+"\n  \n", ""); rec.Code != http.StatusCreated {
		t.Errorf("trailing whitespace: %d %s, want 201", rec.Code, rec.Body.String())
	}
}

func TestQuotationBodyIDs_MalformedIsA400AndNoCommandRuns(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	good := uuid.NewString()
	for name, bad := range map[string]string{"garbage": "not-a-uuid", "padded": " " + good, "wrapped long": good + "extra", "nil": "00000000-0000-0000-0000-000000000000"} {
		w := newBodyIDWorld()
		for label, body := range map[string]string{
			"customer_lead_id": quotationBody(bad, good),
			"product_id":       quotationBody(good, bad),
		} {
			rec := w.post(t, handleCreateQuotation(log, w.app), body, "")
			if rec.Code != http.StatusBadRequest {
				t.Errorf("create, bad %s (%s): %d %s, want 400", label, name, rec.Code, rec.Body.String())
			}
		}
		if len(w.repo.Store) != 0 {
			t.Errorf("%s: a quotation was stored despite a malformed id", name)
		}
		// revise: the quotation must exist, so seed one through the handler first.
		seed := w.post(t, handleCreateQuotation(log, w.app), quotationBody(good, good), "")
		if seed.Code != http.StatusCreated {
			t.Fatalf("seed: %d %s", seed.Code, seed.Body.String())
		}
		var id quotation.ID
		for k := range w.repo.Store {
			id = k
		}
		rec := w.post(t, handleReviseQuotation(log, w.app), `{"items":[{"product_id":"`+bad+`","quantity":1}]}`, id.String())
		if rec.Code != http.StatusBadRequest {
			t.Errorf("revise, bad product_id (%s): %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}
}

func TestQuotationBodyIDs_CanonicalValueReachesTheCommand(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	lead, product := uuid.NewString(), uuid.NewString()
	w := newBodyIDWorld()
	rec := w.post(t, handleCreateQuotation(log, w.app), quotationBody(strings.ToUpper(lead), strings.ToUpper(product)), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var q *quotation.Quotation
	for _, v := range w.repo.Store {
		q = v
	}
	if string(q.CustomerLeadID()) != lead || q.CurrentRevision().Items[0].ProductID != product {
		t.Fatalf("create stored lead=%q product=%q, want canonical %q / %q", q.CustomerLeadID(), q.CurrentRevision().Items[0].ProductID, lead, product)
	}
	other := uuid.NewString()
	rec = w.post(t, handleReviseQuotation(log, w.app), `{"items":[{"product_id":"`+strings.ToUpper(other)+`","quantity":1}]}`, q.ID().String())
	if rec.Code != http.StatusOK {
		t.Fatalf("revise: %d %s", rec.Code, rec.Body.String())
	}
	if got := w.repo.Store[q.ID()].CurrentRevision().Items[0].ProductID; got != other {
		t.Fatalf("revise stored product %q, want canonical %q", got, other)
	}
}

func TestQuotationBodyIDs_AbsentLeadIsStillValidation(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := newBodyIDWorld()
	rec := w.post(t, handleCreateQuotation(log, w.app), quotationBody("", uuid.NewString()), "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("absent customer_lead_id: %d %s, want 422", rec.Code, rec.Body.String())
	}
}
