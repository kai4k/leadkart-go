package product_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

func TestProduct_Correct_HSNAndPack(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	_, _, actor := freshIDs(t)
	hsn, pack, sameForm := " 3004 ", " 10x15 ", "Capsule"

	err := p.Correct(actor, product.Correction{HSNCode: &hsn, PackSize: &pack, DosageForm: &sameForm}, " as on the invoice ", fixedNow)
	if err != nil {
		t.Fatalf("Correct: %v", err)
	}
	if p.HSNCode() != "3004" || p.PackSize() != "10x15" || p.DosageForm() != "Capsule" {
		t.Fatalf("corrected = %q %q %q", p.HSNCode(), p.PackSize(), p.DosageForm())
	}
	events := p.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events = %d", len(events))
	}
	ev, ok := events[0].(product.CorrectedEvent)
	if !ok {
		t.Fatalf("event = %T", events[0])
	}
	if !slices.Equal(ev.ChangedFields, []string{"hsn_code", "pack_size"}) || ev.Reason != "as on the invoice" || ev.ActorID != actor {
		t.Fatalf("event = %+v", ev)
	}
}

func TestProduct_Correct_Refusals(t *testing.T) {
	t.Parallel()
	_, _, actor := freshIDs(t)
	cases := []struct {
		name   string
		c      product.Correction
		reason string
		want   error
	}{
		{"nothing named", product.Correction{}, "why", product.ErrNothingToCorrect},
		{"same values", product.Correction{HSNCode: strPtr("30049099"), PackSize: strPtr("10x10")}, "why", product.ErrNothingToCorrect},
		{"no reason", product.Correction{PackSize: strPtr("1")}, " ", product.ErrInvalid},
		{"long reason", product.Correction{PackSize: strPtr("1")}, strings.Repeat("x", 501), product.ErrInvalid},
		{"bad hsn", product.Correction{HSNCode: strPtr("300")}, "why", product.ErrInvalidHSN},
		{"blank dosage form", product.Correction{DosageForm: strPtr(" ")}, "why", product.ErrInvalid},
		{"long pack", product.Correction{PackSize: strPtr(strings.Repeat("x", 101))}, "why", product.ErrInvalid},
		{"one bad of two", product.Correction{PackSize: strPtr("1x1"), DosageForm: strPtr("")}, "why", product.ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := freshProduct(t)
			err := p.Correct(actor, tc.c, tc.reason, fixedNow)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if p.PackSize() != "10x10" || len(p.PullEvents()) != 0 {
				t.Fatal("a refused correction changed the product")
			}
		})
	}
}

func TestProduct_Update_OwnBrandTrueThenFalse(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	_, _, actor := freshIDs(t)
	for _, want := range []bool{true, false} {
		if err := p.Update(actor, product.UpdateSpec{OwnBrand: &want}, fixedNow); err != nil {
			t.Fatalf("Update %t: %v", want, err)
		}
		got := p.OwnBrand()
		if got == nil || *got != want {
			t.Fatalf("OwnBrand = %v, want %t", got, want)
		}
		events := p.PullEvents()
		if len(events) != 1 {
			t.Fatalf("events = %d", len(events))
		}
		ev, ok := events[0].(product.UpdatedEvent)
		if !ok || !slices.Equal(ev.ChangedFields, []string{"own_brand"}) {
			t.Fatalf("event = %+v", events[0])
		}
		// The same value again, and no value, change nothing.
		for _, spec := range []product.UpdateSpec{{OwnBrand: &want}, {}} {
			if err := p.Update(actor, spec, fixedNow); err != nil || len(p.PullEvents()) != 0 {
				t.Fatalf("unchanged update: err %v", err)
			}
		}
	}
}
