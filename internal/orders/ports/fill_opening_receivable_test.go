package ports

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable/openingreceivabletest"
)

// ADR 0074 for the fill of an opening bill's number (lane OA round 1): a caller who may fill
// (orders.customers.import) but not read the opening receivable (orders.payments.read) gets 204, and the
// number is filled. The 200 with the GET's body is proven through the real mux (cmd/api).
func TestFillOpeningReceivable_AWriterWhoMayNotReadGets204(t *testing.T) {
	t.Parallel()
	tid := uuid.NewString()
	openings := openingreceivabletest.NewFakeRepository()
	o, err := openingreceivable.New(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: tenant.ID(tid), CustomerLeadID: uuid.NewString(), Kind: openingreceivable.KindBill,
		BillDate: time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC), OpenPaise: 40000, ImportID: uuid.NewString(),
		Actor: membership.ID(uuid.NewString()), Now: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := openings.AddMany(t.Context(), tenant.ID(tid), []*openingreceivable.OpeningReceivable{o}); err != nil {
		t.Fatal(err)
	}
	a := app.Application{Commands: app.Commands{FillOpeningReceivableNumber: command.NewFillOpeningReceivableNumberHandler(openings)}}
	c := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, TenantSlug: "acme",
		Permissions: []string{permission.IdentityPermissions.Orders.Customers.Import}}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
	req := httptest.NewRequestWithContext(ctx, http.MethodPatch, "/", strings.NewReader(`{"bill_number":"INV-1"}`))
	req.SetPathValue("openingReceivableId", o.ID().String())
	rec := httptest.NewRecorder()

	handleFillOpeningReceivable(slog.New(slog.NewTextHandler(io.Discard, nil)), a).ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("%d %q, want 204 and no body", rec.Code, rec.Body.String())
	}
	if got, err := openings.GetByID(t.Context(), tenant.ID(tid), o.ID()); err != nil || got.Number() != "INV-1" {
		t.Fatalf("after the fill: %v, %v; want INV-1", got, err)
	}
}
