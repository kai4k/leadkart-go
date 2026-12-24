package scheme_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme"
)

func day(d int) time.Time { return time.Date(2026, time.December, d, 0, 0, 0, 0, time.UTC) }

func terms() scheme.Terms {
	return scheme.Terms{Name: "10+1", ProductID: "p", SKU: "sku", BuyQuantity: 10, FreeQuantity: 1,
		AppliesTo: scheme.AppliesAll, ValidFrom: day(10), ValidTo: day(20)}
}

func TestFreeForWholeMultiplesOnly(t *testing.T) {
	t.Parallel()
	s, err := scheme.New("s", "t", terms(), "m", day(1))
	if err != nil {
		t.Fatal(err)
	}
	for qty, want := range map[int32]int32{9: 0, 10: 1, 19: 1, 25: 2} {
		if got := s.FreeFor(qty); got != want {
			t.Errorf("FreeFor(%d) = %d, want %d", qty, got, want)
		}
	}
}

func TestAppliesOnDatesAndCustomers(t *testing.T) {
	t.Parallel()
	tm := terms()
	tm.AppliesTo, tm.CustomerIDs = scheme.AppliesCustomers, []string{"b", "a", "a"}
	s, err := scheme.New("s", "t", tm, "m", day(1))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Terms().CustomerIDs) != 2 {
		t.Fatalf("customers not deduplicated: %v", s.Terms().CustomerIDs)
	}
	for _, c := range []struct {
		customer string
		on       int
		want     bool
	}{{"a", 9, false}, {"a", 10, true}, {"a", 20, true}, {"a", 21, false}, {"z", 15, false}} {
		if got := s.AppliesOn(c.customer, day(c.on)); got != c.want {
			t.Errorf("AppliesOn(%s, %d) = %v", c.customer, c.on, got)
		}
	}
	s.Deactivate("m", day(2))
	if s.AppliesOn("a", day(15)) {
		t.Error("an inactive scheme applies")
	}
}

func TestChange(t *testing.T) {
	t.Parallel()
	tm := terms()
	tm.AppliesTo, tm.CustomerIDs = scheme.AppliesCustomers, []string{"a"}
	s, err := scheme.New("s", "t", tm, "m", day(1))
	if err != nil {
		t.Fatal(err)
	}
	all := scheme.AppliesAll
	if err := s.Change(scheme.Change{AppliesTo: &all}, 9, "m", day(2)); !errors.Is(err, scheme.ErrVersionConflict) {
		t.Fatalf("stale version: %v", err)
	}
	if err := s.Change(scheme.Change{AppliesTo: &all}, 1, "m", day(2)); err != nil {
		t.Fatal(err)
	}
	if s.Version() != 2 || len(s.Terms().CustomerIDs) != 0 {
		t.Fatalf("version %d customers %v", s.Version(), s.Terms().CustomerIDs)
	}
	before := day(1)
	if err := s.Change(scheme.Change{ValidTo: &before}, 2, "m", day(2)); !errors.Is(err, scheme.ErrInvalid) {
		t.Fatalf("end before start: %v", err)
	}
}
