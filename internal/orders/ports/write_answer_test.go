package ports

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/decide"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// ADR 0074 + 0075 for Orders: a quotation write answers the body GET returns to a caller who
// may read it AND sees the quotation's lead in their scope; 204 to one who may not; 204 (never
// an error) when the follow-up read fails after the write committed.

type failingQuotations struct{ quotation.Repository }

func (failingQuotations) GetByID(context.Context, tenant.ID, quotation.ID) (*quotation.Quotation, error) {
	return nil, errors.New("read side down")
}

// assignees is a leadscope.LeadSource over one lead's assignee.
type assignees struct{ lead, assignee string }

func (a assignees) LeadIDsAssignedTo(context.Context, tenancy.ID, []string) ([]string, error) {
	return []string{a.lead}, nil
}

func (a assignees) AssigneeOf(_ context.Context, _ tenancy.ID, lead string) (string, bool, error) {
	if lead == a.lead {
		return a.assignee, true, nil
	}
	return "", false, nil
}

func TestWriteQuotationResult_TheGETBodyThe204AndTheReadFailure(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	q := permission.IdentityPermissions.Orders.Quotations
	tid, id, lead := uuid.NewString(), uuid.NewString(), uuid.NewString()
	caller := uuid.NewString()
	repo := quotationtest.NewFakeRepository()
	quo, err := quotation.New(quotation.NewInput{NumberSeq: 1,
		ID: quotation.ID(id), TenantID: tenant.ID(tid), CustomerLeadID: quotation.CustomerLeadID(lead),
		InitialItems:          []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Description: "d", Quantity: 1, UnitMrpPaise: 100, UnitSalePaise: 100, GstRateBps: 500}},
		CreatedByMembershipID: "0190a000-0000-7000-8000-0000000000aa", Now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC),
		TaxBasis: quotationtest.Within,
	})
	if err != nil {
		t.Fatalf("quotation.New: %v", err)
	}
	if err := repo.Add(t.Context(), quo); err != nil {
		t.Fatal(err)
	}
	build := func(r quotation.Repository, assignee string) app.Application {
		return app.Application{Queries: app.Queries{
			GetQuotation:      query.NewGetQuotationHandler(r, assignees{lead: lead, assignee: assignee}),
			QuotationDiscount: query.NewQuotationDiscountHandler(query.NewApprovalReads(approvaltest.NewFakeRepository(), decide.New(noTeam{}, quotationtest.Policy{}), noNames{})),
		}}
	}
	request := func(perms ...string) *http.Request {
		c := &jwt.Claims{MembershipID: caller, TenantID: tid, TenantSlug: "acme", Permissions: perms}
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
		return httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody)
	}

	get := httptest.NewRecorder()
	gr := request(q.Read, q.ReadAll)
	gr.SetPathValue("quotationId", id)
	handleGetQuotation(log, build(repo, uuid.NewString())).ServeHTTP(get, gr)
	if get.Code != http.StatusOK {
		t.Fatalf("GET: %d %s", get.Code, get.Body.String())
	}

	tests := []struct {
		name       string
		app        app.Application
		perms      []string
		wantStatus int
		wantBody   string
	}{
		{"a reader with read_all gets the GET's body", build(repo, uuid.NewString()), []string{q.Read, q.ReadAll}, http.StatusOK, get.Body.String()},
		{"a reader whose lead it is gets the GET's body", build(repo, caller), []string{q.Read}, http.StatusOK, get.Body.String()},
		{"a writer without read gets 204", build(repo, caller), []string{q.Manage}, http.StatusNoContent, ""},
		{"a reader of someone else's lead gets 204 (out of scope)", build(repo, uuid.NewString()), []string{q.Read}, http.StatusNoContent, ""},
		{"a read failing after the commit is 204", build(failingQuotations{repo}, caller), []string{q.Read, q.ReadAll}, http.StatusNoContent, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			writeQuotationResult(rec, log, request(tt.perms...), tt.app, tenant.ID(tid), quotation.ID(id), "revise quotation", nil)
			if rec.Code != tt.wantStatus || rec.Body.String() != tt.wantBody {
				t.Fatalf("%d %q, want %d %q", rec.Code, rec.Body.String(), tt.wantStatus, tt.wantBody)
			}
		})
	}
}
