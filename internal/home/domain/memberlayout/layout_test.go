package memberlayout_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/home/domain/memberlayout"
)

func TestReplaceAndReset(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m, err := memberlayout.NewMemberLayout("t", "m", "owner")
	if err != nil {
		t.Fatal(err)
	}
	l := memberlayout.Layout{Lanes: [][]string{{"pipeline", "unknown_card"}}, Hidden: []string{"campus"}}
	if err := m.Replace(l, 0, now); err != nil || m.Version() != 1 || !m.Layout().Listed("pipeline") {
		t.Fatalf("save: %v, version %d", err, m.Version())
	}
	if err := m.Replace(l, 0, now); !errors.Is(err, memberlayout.ErrVersionConflict) {
		t.Fatalf("stale save = %v", err)
	}
	m.Reset(now)
	if !m.Layout().Reset || m.Version() != 2 {
		t.Fatal("reset is stored as a new version")
	}
}

func TestReplaceRefusesBadLayouts(t *testing.T) {
	t.Parallel()
	for field, l := range map[string]memberlayout.Layout{
		"lanes":       {Lanes: make([][]string, 5)},
		"lanes[0]":    {Lanes: [][]string{make([]string, 13)}},
		"lanes[1][0]": {Lanes: [][]string{{"a"}, {"a"}}},
		"hidden[0]":   {Hidden: []string{"Not A Key"}},
	} {
		var bad *memberlayout.ValidationError
		m, err := memberlayout.NewMemberLayout("t", "m", "owner")
		if err != nil {
			t.Fatal(err)
		}
		err = m.Replace(l, 0, time.Time{})
		if !errors.As(err, &bad) || bad.Fields[field] == nil {
			t.Errorf("%s: %v", field, err)
		}
	}
}
