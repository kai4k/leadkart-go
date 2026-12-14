package ports

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill/billtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication/creditapplicationtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
)

// inlineUoW runs fn directly: no real transaction (the integration tests prove atomicity).
type inlineUoW struct{}

func (inlineUoW) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}

// oneNumber allocates sequence 1 of every kind.
type oneNumber struct{}

func (oneNumber) Allocate(context.Context, tenant.ID, membership.ID, docnumber.Kind) (int64, error) {
	return 1, nil
}

// A payment set against an opening that owes nothing, an on-account payment of the old books or an advance
// imported below zero, answers 409 target_not_open on the wire (the apply-credit vocabulary), and no payment
// is written.
func TestRecordPayment_AnOpeningThatOwesNothingIs409TargetNotOpen(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())

	suppliers := suppliertest.NewFakeRepository()
	sup, err := command.NewCreateSupplierHandler(suppliers, clock, func() supplier.ID { return supplier.ID(uuid.NewString()) }).
		Handle(t.Context(), command.CreateSupplierCommand{TenantID: tid, Actor: actor, Details: supplier.Details{
			Name: "Carton Co", Kind: supplier.KindPacking, StateCode: "29", PaymentTermsDays: 45}})
	if err != nil {
		t.Fatal(err)
	}
	openings := openingpayabletest.NewFakeRepository()
	opening := func(kind openingpayable.Kind, open int64) openingpayable.ID {
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(uuid.NewString()), TenantID: tid,
			SupplierID: sup.SupplierID.String(), Kind: kind, BillDate: now.AddDate(0, -2, 0), OpenPaise: open,
			ImportID: uuid.NewString(), Actor: actor, Now: now})
		if err != nil {
			t.Fatal(err)
		}
		if err := openings.AddMany(t.Context(), tid, []*openingpayable.OpeningPayable{o}); err != nil {
			t.Fatal(err)
		}
		return o.ID()
	}
	payments := paymenttest.NewFakeRepository()
	s := server{log: slog.New(slog.NewTextHandler(io.Discard, nil)), a: app.Application{Now: clock, Commands: app.Commands{
		RecordPayment: command.NewRecordPaymentHandler(inlineUoW{}, payments, creditapplicationtest.NewFakeRepository(), billtest.NewFakeRepository(), openings,
			suppliers, nil, oneNumber{}, clock, func() payment.ID { return payment.ID(uuid.NewString()) },
			func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }),
	}}}
	c := &jwt.Claims{MembershipID: actor.String(), TenantID: tid.String(), TenantSlug: "acme",
		Permissions: []string{permission.IdentityPermissions.Purchase.Payments.Record}}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid.String()))

	for name, id := range map[string]openingpayable.ID{
		"an on-account payment of the old books": opening(openingpayable.KindOnAccount, -40000),
		"an advance imported below zero":         opening(openingpayable.KindBill, -5000),
	} {
		body := `{"supplier_id":"` + sup.SupplierID.String() + `","amount_paise":100,"method":"neft","reference":"UTR1",` +
			`"paid_on":"2026-12-14","allocations":[{"opening_payable_id":"` + id.String() + `","amount_paise":100}]}`
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body))
		rec := httptest.NewRecorder()

		s.recordPayment(rec, req)

		var got struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: %d %q: %v", name, rec.Code, rec.Body.String(), err)
		}
		if rec.Code != http.StatusConflict || got.Error != settlement.CodeTargetNotOpen {
			t.Fatalf("%s: %d %q, want 409 %s", name, rec.Code, rec.Body.String(), settlement.CodeTargetNotOpen)
		}
	}
	if len(payments.Payments) != 0 {
		t.Fatalf("a refused payment wrote %d rows", len(payments.Payments))
	}
}
