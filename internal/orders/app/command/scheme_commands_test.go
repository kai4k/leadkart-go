package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme"
	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme/schemetest"
)

func TestSchemeCommands(t *testing.T) {
	t.Parallel()
	ctx, tid := t.Context(), tenancy.ID(uuid.NewString())
	repo, catalog := schemetest.NewFakeRepository(), quotationtest.NewFakeCatalog()
	create := command.NewCreateSchemeHandler(repo, catalog, now, func() scheme.ID { return "s1" })
	terms := scheme.Terms{Name: "10+1", ProductID: "p", BuyQuantity: 10, FreeQuantity: 1,
		AppliesTo: scheme.AppliesAll, ValidFrom: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}

	catalog.Strict = true
	if _, err := create.Handle(ctx, command.CreateSchemeCommand{TenantID: tid, Terms: terms, By: "m"}); !errors.Is(err, command.ErrSchemeProductUnknown) {
		t.Fatalf("unknown product: %v", err)
	}
	catalog.Strict = false
	id, err := create.Handle(ctx, command.CreateSchemeCommand{TenantID: tid, Terms: terms, By: "m"})
	if err != nil {
		t.Fatal(err)
	}

	name := "new name"
	update := command.NewUpdateSchemeHandler(repo, now)
	cmd := command.UpdateSchemeCommand{TenantID: tid, SchemeID: id, Change: scheme.Change{Name: &name}, ExpectedVersion: 2, By: "m"}
	if err := update.Handle(ctx, cmd); !errors.Is(err, scheme.ErrVersionConflict) {
		t.Fatalf("stale version: %v", err)
	}
	cmd.ExpectedVersion = 1
	if err := update.Handle(ctx, cmd); err != nil || repo.Rows[id].Terms().Name != name {
		t.Fatalf("update: %v", err)
	}

	off := command.NewSetSchemeActiveHandler(repo, now)
	if err := off.Handle(ctx, command.SetSchemeActiveCommand{TenantID: tid, SchemeID: id, By: "m"}); err != nil {
		t.Fatal(err)
	}
	if got := repo.Rows[id].DisplayStatus(now()); got != scheme.StatusInactive {
		t.Fatalf("status = %s", got)
	}
}

func TestQuotationWithScheme(t *testing.T) {
	t.Parallel()
	ctx, tid, lead, product := t.Context(), tenancy.ID(uuid.NewString()), uuid.NewString(), uuid.NewString()
	s, err := scheme.New("s1", tid, scheme.Terms{Name: "10+1", ProductID: product, SKU: "SKU-1", BuyQuantity: 10, FreeQuantity: 1,
		AppliesTo: scheme.AppliesAll, ValidFrom: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}, "m", now())
	if err != nil {
		t.Fatal(err)
	}
	on := func(p *commercepolicy.Policy) { p.Pricing.SchemeEnabled = true }
	for name, c := range map[string]struct {
		policy   func(*commercepolicy.Policy)
		product  string
		quantity int32
		want     error
		free     int32
	}{
		"25 gives 2":    {on, product, 25, nil, 2},
		"below the buy": {on, product, 9, command.ErrSchemeNotApplicable, 0},
		"other product": {on, uuid.NewString(), 10, command.ErrSchemeNotApplicable, 0},
		"switched off":  {nil, product, 10, command.ErrSchemesOff, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			quotes := quotationtest.NewFakeRepository()
			h := command.NewCreateQuotationHandler(fakeUoW{}, quotes, documentnumbertest.NewFakeAllocator(), quotationtest.NewFakeCatalog(),
				quotationtest.Policy{Set: c.policy}, quotationtest.SupplyStates{}, std30(), now, qID).
				WithSchemes(schemetest.NewFakeRepository(s))
			id, err := h.Handle(ctx, command.CreateQuotationCommand{TenantID: tid, CustomerLeadID: lead, CreatedByMembershipID: "m",
				Items: []command.QuotationLine{{ProductID: c.product, Quantity: c.quantity, SchemeID: "s1"}}})
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if c.want != nil {
				return
			}
			q, err := quotes.GetByID(ctx, tid, id)
			if err != nil {
				t.Fatal(err)
			}
			item := q.CurrentRevision().Items[0]
			if item.FreeQuantity != c.free || item.Units() != int64(c.quantity+c.free) {
				t.Errorf("free = %d, units = %d", item.FreeQuantity, item.Units())
			}
			// Free units are worth nothing: 25 billed at ₹90.
			totals, err := q.CurrentRevision().Totals(gsttax.Sales{})
			if got := totals.SubtotalPaise; err != nil || got != int64(c.quantity)*9000 {
				t.Errorf("subtotal = %d, %v", got, err)
			}
		})
	}
}
