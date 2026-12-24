package command_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// The company lists the product handlers read: a 12% rate, a nil rate (0%), a
// deactivated 5% rate, and two drug schedule classes under the given mode.
type lists struct {
	eighteen, nilRated, retired string
	classA, classB              string
	// classOff is a class of the list that was made inactive (ADR 0073).
	classOff string
}

func policyLists(mode string) (policytest.Reader, lists) {
	l := lists{eighteen: uuid.NewString(), nilRated: uuid.NewString(), retired: uuid.NewString(), classA: uuid.NewString(), classB: uuid.NewString(), classOff: uuid.NewString()}
	p := commercepolicy.Default()
	p.Tax.GSTRates = []commercepolicy.GSTRate{
		{ID: l.eighteen, RateBps: 1800, Label: "GST 18%", ConfirmedBy: "CA", ConfirmedOn: "2026-10-30", Active: true},
		{ID: l.nilRated, RateBps: 0, Label: "Nil", ConfirmedBy: "CA", ConfirmedOn: "2026-10-30", Active: true},
		{ID: l.retired, RateBps: 500, Label: "GST 5%", ConfirmedBy: "CA", ConfirmedOn: "2026-10-30", Active: false},
	}
	p.DrugSchedule = commercepolicy.DrugSchedule{Mode: mode, Classes: []commercepolicy.ScheduleClass{
		{ID: l.classA, Label: "Class A", Active: true}, {ID: l.classB, Label: "Class B", Active: true},
		{ID: l.classOff, Label: "Class Off", Active: false},
	}}
	return policytest.Reader{Value: commercepolicy.Versioned{Version: 3, Policy: p}}, l
}

func newCreate(repo product.Repository, mode string) (command.CreateProductHandler, lists) {
	pol, l := policyLists(mode)
	return command.NewCreateProductHandler(repo, pol, func() time.Time { return fixedNow }, testNewProductID), l
}

func baseCreate(t *testing.T, sku, rateID string) command.CreateProductCommand {
	t.Helper()
	return command.CreateProductCommand{
		TenantID: newTenantID(t), ActorMembershipID: newMembershipID(t),
		SKU: sku, Name: "Amoxicillin 500 mg", DosageForm: "Capsule", PackSize: "10x10", HSNCode: "30049099",
		GSTRateID: rateID, Manufacturer: "Acme",
	}
}

func fieldCodes(t *testing.T, err error, field string) []string {
	t.Helper()
	var r *product.FieldRefusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a field refusal", err)
	}
	return r.Fields[field]
}

func TestCreateProductHandler_HappyPath_TakesTheRateOfTheChosenListEntry(t *testing.T) {
	t.Parallel()
	repo := newFakeProductRepo()
	h, l := newCreate(repo, commercepolicy.DrugScheduleOptional)
	cmd := baseCreate(t, "AMOX-500", l.eighteen)
	cmd.DefaultSaleRatePaise, cmd.GenericName, cmd.Composition, cmd.StorageCondition = 12500, " amoxicillin ", "Amoxicillin 500 mg", "Below 25 C"

	out, err := h.Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	p, _ := repo.GetByID(t.Context(), cmd.TenantID, out.ProductID)
	if rateOf(p) != 1800 || p.GSTRateID() != l.eighteen || p.DefaultSaleRatePaise() != 12500 || p.GenericName() != "amoxicillin" || p.StorageCondition() != "Below 25 C" {
		t.Fatalf("stored rate %d id %s default %d generic %q storage %q", rateOf(p), p.GSTRateID(), p.DefaultSaleRatePaise(), p.GenericName(), p.StorageCondition())
	}
	if p.DrugScheduleClassID() != "" {
		t.Fatal("a product carries no schedule unless one is chosen (nullable)")
	}
}

// There is no default rate: a missing, unknown or deactivated entry is refused by
// field, and nothing is written. A nil-rated entry (0%) is a rate like any other.
func TestCreateProductHandler_GSTComesOnlyFromTheCompanyList(t *testing.T) {
	t.Parallel()
	repo := newFakeProductRepo()
	h, l := newCreate(repo, commercepolicy.DrugScheduleOptional)

	cmd := baseCreate(t, "G-1", "")
	cmd.ProductCategory = "Nutraceuticals" // the old category fallback must not apply
	if _, err := h.Handle(t.Context(), cmd); !slices.Equal(fieldCodes(t, err, "gst_rate_id"), []string{product.CodeRequired}) {
		t.Fatalf("no rate: %v", err)
	}
	if _, err := h.Handle(t.Context(), baseCreate(t, "G-2", uuid.NewString())); !slices.Equal(fieldCodes(t, err, "gst_rate_id"), []string{product.CodeNotInList}) {
		t.Fatalf("a rate that is not in the list: %v", err)
	}
	if _, err := h.Handle(t.Context(), baseCreate(t, "G-3", l.retired)); !slices.Equal(fieldCodes(t, err, "gst_rate_id"), []string{product.CodeInactive}) {
		t.Fatalf("a deactivated rate: %v", err)
	}
	if repo.AddCalls != 0 {
		t.Fatalf("a refused product was written: %d", repo.AddCalls)
	}
	nilCmd := baseCreate(t, "G-4", l.nilRated)
	out, err := h.Handle(t.Context(), nilCmd)
	if err != nil {
		t.Fatalf("a nil rate: %v", err)
	}
	if p, _ := repo.GetByID(t.Context(), nilCmd.TenantID, out.ProductID); rateOf(p) != 0 {
		t.Fatalf("the nil-rated entry stores 0%%, got %d", rateOf(p))
	}
}

// The form's fields reach the aggregate. An absent expiry-alert threshold takes the
// BRD default (90 days); an explicit 0 switches the alert off and is kept.
func TestCreateProductHandler_FormFields(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		threshold     *int
		wantThreshold int
	}{
		{"absent threshold takes the default", nil, product.ExpiryAlertThresholdDaysDefault},
		{"explicit zero stays zero", new(0), 0},
		{"explicit threshold is kept", new(30), 30},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := newFakeProductRepo()
			h, l := newCreate(repo, commercepolicy.DrugScheduleOptional)
			cmd := baseCreate(t, "FORM-1", l.eighteen)
			cmd.ProductCategory, cmd.ReorderLevel, cmd.ExpiryAlertThresholdDays = "Cardiac", 40, tc.threshold

			out, err := h.Handle(t.Context(), cmd)
			if err != nil {
				t.Fatalf("Handle: %v", err)
			}
			p, err := repo.GetByID(t.Context(), cmd.TenantID, out.ProductID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if p.ProductCategory() != "Cardiac" || p.ReorderLevel() != 40 || p.ExpiryAlertThresholdDays() != tc.wantThreshold {
				t.Fatalf("stored category %q reorder %d threshold %d; want Cardiac, 40, %d",
					p.ProductCategory(), p.ReorderLevel(), p.ExpiryAlertThresholdDays(), tc.wantThreshold)
			}
		})
	}
}
