package pricelist_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
)

func day(d int) time.Time { return time.Date(2027, 3, d, 0, 0, 0, 0, time.UTC) }

func draft(t *testing.T, terms pricelist.Terms) *pricelist.List {
	t.Helper()
	l, err := pricelist.New("id", "tenant", terms, "member", day(1))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestNew_TierAndPartyRules(t *testing.T) {
	t.Parallel()
	ok := pricelist.Terms{Name: "Stockist", Tier: pricelist.TierPTS, ValidFrom: day(1)}
	if got := draft(t, ok).Status(); got != pricelist.StatusDraft {
		t.Fatalf("status %q", got)
	}
	for name, terms := range map[string]pricelist.Terms{
		"party without customer":  {Name: "a", Tier: pricelist.TierParty, ValidFrom: day(1)},
		"tier list with customer": {Name: "a", Tier: pricelist.TierPTR, LeadID: "lead", ValidFrom: day(1)},
		"unknown tier":            {Name: "a", Tier: "mrp", ValidFrom: day(1)},
		"no name":                 {Tier: pricelist.TierPTR, ValidFrom: day(1)},
		"no start":                {Name: "a", Tier: pricelist.TierPTR},
		"ends before start":       {Name: "a", Tier: pricelist.TierPTR, ValidFrom: day(5), ValidTo: day(4)},
	} {
		if _, err := pricelist.New("id", "tenant", terms, "member", day(1)); !errors.Is(err, pricelist.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestStartedList_OnlyEndDateChanges(t *testing.T) {
	t.Parallel()
	l := draft(t, pricelist.Terms{Name: "PTR", Tier: pricelist.TierPTR, ValidFrom: day(10)})
	if err := l.Activate(1, "member", day(1)); err != nil {
		t.Fatal(err)
	}
	// Not started yet: still editable.
	if err := l.EditItems(2, day(9), "member", day(9)); err != nil {
		t.Fatalf("before the start: %v", err)
	}
	// The first day freezes it.
	if err := l.EditItems(3, day(10), "member", day(10)); !errors.Is(err, pricelist.ErrFrozen) {
		t.Fatalf("items on the first day: %v", err)
	}
	name := "x"
	if err := l.Change(pricelist.Change{Name: &name}, 3, day(10), "member", day(10)); !errors.Is(err, pricelist.ErrFrozen) {
		t.Fatalf("rename: %v", err)
	}
	end := day(31)
	if err := l.Change(pricelist.Change{ValidTo: &end}, 3, day(10), "member", day(10)); err != nil {
		t.Fatalf("end date: %v", err)
	}
	if l.Version() != 4 {
		t.Fatalf("version %d", l.Version())
	}
	if err := l.Change(pricelist.Change{ValidTo: &end}, 3, day(10), "member", day(10)); !errors.Is(err, pricelist.ErrVersionConflict) {
		t.Fatalf("stale: %v", err)
	}
}

func TestDraft_NeverFrozen_AndDisplayStatus(t *testing.T) {
	t.Parallel()
	l := draft(t, pricelist.Terms{Name: "PTR", Tier: pricelist.TierPTR, ValidFrom: day(2), ValidTo: day(3)})
	if err := l.EditItems(1, day(20), "member", day(20)); err != nil {
		t.Fatal(err)
	}
	if got := l.DisplayStatus(day(2)); got != pricelist.StatusDraft {
		t.Fatal(got)
	}
	if err := l.Activate(2, "member", day(1)); err != nil {
		t.Fatal(err)
	}
	for on, want := range map[int]string{1: pricelist.StatusUpcoming, 2: pricelist.StatusActive, 3: pricelist.StatusActive, 4: pricelist.StatusExpired} {
		if got := l.DisplayStatus(day(on)); got != want {
			t.Errorf("day %d: %s, want %s", on, got, want)
		}
	}
}
