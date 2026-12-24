package scheme_test

import (
	"errors"
	"strconv"
	"strings"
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

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*scheme.Terms){
		"no product":          func(x *scheme.Terms) { x.ProductID = "" },
		"no sku":              func(x *scheme.Terms) { x.SKU = "" },
		"no buy quantity":     func(x *scheme.Terms) { x.BuyQuantity = 0 },
		"free over the cap":   func(x *scheme.Terms) { x.FreeQuantity = scheme.MaxQuantity + 1 },
		"no start":            func(x *scheme.Terms) { x.ValidFrom = time.Time{} },
		"ends before start":   func(x *scheme.Terms) { x.ValidTo = day(9) },
		"blank name":          func(x *scheme.Terms) { x.Name = " " },
		"long name":           func(x *scheme.Terms) { x.Name = strings.Repeat("x", scheme.MaxNameRunes+1) },
		"NUL in name":         func(x *scheme.Terms) { x.Name = "a\x00" },
		"all with customers":  func(x *scheme.Terms) { x.CustomerIDs = []string{"c"} },
		"customers with none": func(x *scheme.Terms) { x.AppliesTo = scheme.AppliesCustomers },
		"too many customers": func(x *scheme.Terms) {
			x.AppliesTo = scheme.AppliesCustomers
			for i := range scheme.MaxCustomers + 1 {
				x.CustomerIDs = append(x.CustomerIDs, strconv.Itoa(i))
			}
		},
	} {
		x := terms()
		edit(&x)
		if _, err := scheme.New("s", "t", x, "m", day(1)); !errors.Is(err, scheme.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := scheme.New("s", "t", terms(), "", day(1)); !errors.Is(err, scheme.ErrInvalid) {
		t.Errorf("no author: %v", err)
	}
}

func TestTurnOffAndOn(t *testing.T) {
	t.Parallel()
	s, err := scheme.New("s", "t", terms(), "m", day(1))
	if err != nil {
		t.Fatal(err)
	}
	if s.DisplayStatus(day(9)) != scheme.StatusUpcoming || s.DisplayStatus(day(21)) != scheme.StatusExpired {
		t.Fatal("the dates decide upcoming and expired")
	}
	if s.Activate("m", day(2)) || !s.Deactivate("m", day(2)) || s.Deactivate("m", day(2)) {
		t.Fatal("only a real turn counts")
	}
	if s.DisplayStatus(day(15)) != scheme.StatusInactive || s.Version() != 2 {
		t.Fatalf("status %s version %d", s.DisplayStatus(day(15)), s.Version())
	}
	if !s.Activate("m", day(3)) || s.Version() != 3 {
		t.Fatal("activate offers it again")
	}
}
