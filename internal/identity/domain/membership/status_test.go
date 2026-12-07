package membership_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

func TestStatus_String(t *testing.T) {
	t.Parallel()
	cases := []struct {
		s    membership.Status
		want string
	}{
		{membership.StatusUnknown, "unknown"},
		{membership.StatusActive, "active"},
		{membership.StatusInactive, "inactive"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			if got := tc.s.String(); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseStatus(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		raw     string
		want    membership.Status
		wantErr bool
	}{
		{"active", "active", membership.StatusActive, false},
		{"inactive", "inactive", membership.StatusInactive, false},
		{"unknown", "unknown", membership.StatusUnknown, true},
		{"empty", "", membership.StatusUnknown, true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := membership.ParseStatus(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q", tc.raw)
				}
				if !errors.Is(err, membership.ErrInvalid) {
					t.Errorf("expected errors.Is ErrInvalid")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseStatus_Left(t *testing.T) {
	t.Parallel()
	got, err := membership.ParseStatus("left")
	if err != nil || got != membership.StatusLeft {
		t.Fatalf("ParseStatus(left) = %v, %v; want StatusLeft", got, err)
	}
	if s := membership.StatusLeft.String(); s != "left" {
		t.Fatalf("StatusLeft.String() = %q, want left", s)
	}
}

// Current = still with the company: Active or Inactive (switched off). A leaver is not.
func TestStatus_IsCurrent(t *testing.T) {
	t.Parallel()
	cases := map[membership.Status]bool{
		membership.StatusActive:   true,
		membership.StatusInactive: true,
		membership.StatusLeft:     false,
		membership.StatusUnknown:  false,
	}
	for s, want := range cases {
		if got := s.IsCurrent(); got != want {
			t.Errorf("%v.IsCurrent() = %v, want %v", s, got, want)
		}
	}
}
