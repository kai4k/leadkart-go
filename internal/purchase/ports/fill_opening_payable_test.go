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
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
)

// ADR 0074 for the fill of an opening bill's number (lane OA round 1): a caller who may fill
// (purchase.suppliers.import) but not read the opening payable (purchase.payments.read) gets 204, and the
// number is filled. The 200 with the GET's body is proven through the real mux (cmd/api).
func TestFillOpeningPayable_AWriterWhoMayNotReadGets204(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	tid := uuid.NewString()
	openings := openingpayabletest.NewFakeRepository()
	o, err := openingpayable.New(openingpayable.NewInput{
		ID: openingpayable.ID(uuid.NewString()), TenantID: tenant.ID(tid), SupplierID: uuid.NewString(), Kind: openingpayable.KindBill,
		BillDate: now.AddDate(0, -2, 0), OpenPaise: 40000, ImportID: uuid.NewString(), Actor: membership.ID(uuid.NewString()), Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := openings.AddMany(t.Context(), tenant.ID(tid), []*openingpayable.OpeningPayable{o}); err != nil {
		t.Fatal(err)
	}
	s := server{log: slog.New(slog.NewTextHandler(io.Discard, nil)), a: app.Application{
		Commands: app.Commands{FillOpeningPayableNumber: command.NewFillOpeningPayableNumberHandler(openings, func() time.Time { return now })},
	}}
	c := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, TenantSlug: "acme",
		Permissions: []string{permission.IdentityPermissions.Purchase.Suppliers.Import}}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
	req := httptest.NewRequestWithContext(ctx, http.MethodPatch, "/", strings.NewReader(`{"bill_number":"SB-1"}`))
	req.SetPathValue("openingPayableId", o.ID().String())
	rec := httptest.NewRecorder()

	s.fillOpeningPayable(rec, req)

	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("%d %q, want 204 and no body", rec.Code, rec.Body.String())
	}
	if got := openings.Store[o.ID()]; got.Number() != "SB-1" {
		t.Fatalf("after the fill: %q, want SB-1", got.Number())
	}
}
