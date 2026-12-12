package ports

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// ADR 0076 N-9, W11: a consignment note follows its order's lead scope.

type fakeOrderLeads struct{ order, lead string }

func (f fakeOrderLeads) LeadOfOrder(_ context.Context, _ tenancy.ID, orderID string) (string, bool, error) {
	if orderID == f.order {
		return f.lead, true, nil
	}
	return "", false, nil
}

type fakeAssignments struct{ lead, assignee string }

func (f fakeAssignments) LeadIDsAssignedTo(context.Context, tenancy.ID, []string) ([]string, error) {
	return []string{f.lead}, nil
}

func (f fakeAssignments) AssigneeOf(_ context.Context, _ tenancy.ID, lead string) (string, bool, error) {
	if lead == f.lead {
		return f.assignee, true, nil
	}
	return "", false, nil
}

func TestNotes_OutsideTheOrdersScopeAreNotFoundAndNoCommandRuns(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := permission.IdentityPermissions.Dispatch.ConsignmentNotes
	allOrders := permission.IdentityPermissions.Orders.Orders.ReadAll
	tid, noteID, orderID, lead, caller := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	repo := consignmentnotetest.NewFakeRepository()
	note, err := consignmentnote.New(consignmentnote.NewInput{
		ID: consignmentnote.ID(noteID), TenantID: tenant.ID(tid), OrderID: consignmentnote.OrderID(orderID), CustomerLeadID: consignmentnote.LeadID(lead),
		CarrierName: "c", BoxCount: 1, WeightGrams: 1, CreatedByMembershipID: "0190a000-0000-7000-8000-0000000000aa",
		Now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Add(t.Context(), note); err != nil {
		t.Fatal(err)
	}
	// the zero command handlers panic if reached: a refused write must never run them
	build := func(assignee string) app.Application {
		return app.Application{
			Queries:         app.Queries{GetConsignmentNote: query.NewGetConsignmentNoteHandler(repo), GetConsignmentNoteByOrder: query.NewGetConsignmentNoteByOrderHandler(repo)},
			OrderLeads:      fakeOrderLeads{order: orderID, lead: lead},
			LeadAssignments: fakeAssignments{lead: lead, assignee: assignee},
		}
	}
	request := func(method, target, body string, perms ...string) *http.Request {
		c := &jwt.Claims{MembershipID: caller, TenantID: tid, TenantSlug: "acme", Permissions: perms}
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
		r := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
		r.SetPathValue("consignmentNoteId", noteID)
		return r
	}
	tests := []struct {
		name    string
		handler func(app.Application) http.Handler
		method  string
		target  string
		body    string
		perms   []string
		assign  string // the lead's assignee
		want    int
	}{
		{"get: someone else's order", func(a app.Application) http.Handler { return handleGet(log, a) }, "GET", "/", "", []string{d.Read}, uuid.NewString(), 404},
		{"get: my order", func(a app.Application) http.Handler { return handleGet(log, a) }, "GET", "/", "", []string{d.Read}, caller, 200},
		{"get: the all scope", func(a app.Application) http.Handler { return handleGet(log, a) }, "GET", "/", "", []string{d.Read, allOrders}, uuid.NewString(), 200},
		{"by order: someone else's order", func(a app.Application) http.Handler { return handleGetByOrder(log, a) }, "GET", "/?order_id=" + orderID, "", []string{d.Read}, uuid.NewString(), 404},
		{"by order: an unknown order", func(a app.Application) http.Handler { return handleGetByOrder(log, a) }, "GET", "/?order_id=" + uuid.NewString(), "", []string{d.Read}, caller, 404},
		{"dispatch: someone else's order", func(a app.Application) http.Handler { return handleRequestDispatch(log, a) }, "POST", "/", `{"docket_number":"D"}`, []string{d.Manage}, uuid.NewString(), 404},
		{"in-transit: someone else's order", func(a app.Application) http.Handler { return handleMarkInTransit(log, a) }, "POST", "/", "", []string{d.Manage}, uuid.NewString(), 404},
		{"delivered: someone else's order", func(a app.Application) http.Handler { return handleMarkDelivered(log, a) }, "POST", "/", "", []string{d.Manage}, uuid.NewString(), 404},
		{"failed: someone else's order", func(a app.Application) http.Handler { return handleMarkFailed(log, a) }, "POST", "/", `{"reason":"r"}`, []string{d.Manage}, uuid.NewString(), 404},
		{"create: someone else's order", func(a app.Application) http.Handler { return handleCreate(log, a) }, "POST", "/", `{"order_id":"` + orderID + `","carrier_name":"c","box_count":1,"weight_grams":1}`, []string{d.Manage}, uuid.NewString(), 404},
		{"create: an unknown order", func(a app.Application) http.Handler { return handleCreate(log, a) }, "POST", "/", `{"order_id":"` + uuid.NewString() + `","carrier_name":"c","box_count":1,"weight_grams":1}`, []string{d.Manage}, caller, 404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			tt.handler(build(tt.assign)).ServeHTTP(rec, request(tt.method, tt.target, tt.body, tt.perms...))
			if rec.Code != tt.want {
				t.Fatalf("%d %s, want %d", rec.Code, rec.Body.String(), tt.want)
			}
		})
	}
}
