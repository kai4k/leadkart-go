package leadaccount_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

func intp(n int) *int { return &n }

func dayp(y int, m time.Month, d int) *time.Time {
	t := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return &t
}

func TestNewEntitlement_Rules(t *testing.T) {
	t.Parallel()
	today := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		mode      leadaccount.PricingMode
		allowance *int
		endsOn    *time.Time
		cap       *int
		wantErr   bool
	}{
		{"complimentary unlimited", leadaccount.ModeComplimentary, nil, nil, nil, false},
		{"complimentary with every limit", leadaccount.ModeComplimentary, intp(50), dayp(2026, 12, 31), intp(5), false},
		{"ends today is valid", leadaccount.ModeComplimentary, nil, dayp(2026, 12, 17), nil, false},
		{"allowance zero", leadaccount.ModeComplimentary, intp(0), nil, nil, true},
		{"ends yesterday", leadaccount.ModeComplimentary, nil, dayp(2026, 12, 16), nil, true},
		{"cap zero", leadaccount.ModeComplimentary, nil, nil, intp(0), true},
		{"allowance past the column", leadaccount.ModeComplimentary, intp(leadaccount.MaxCount + 1), nil, nil, true},
		{"cap past the column", leadaccount.ModeComplimentary, nil, nil, intp(leadaccount.MaxCount + 1), true},
		{"allowance at the bound", leadaccount.ModeComplimentary, intp(leadaccount.MaxCount), nil, nil, false},
		{"paid carries no allowance", leadaccount.ModePaid, intp(5), nil, nil, true},
		{"paid carries no end date", leadaccount.ModePaid, nil, dayp(2026, 12, 31), nil, true},
		{"paid carries no cap", leadaccount.ModePaid, nil, nil, intp(1), true},
		{"paid bare", leadaccount.ModePaid, nil, nil, nil, false},
		{"unknown mode", leadaccount.PricingMode("free"), nil, nil, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := leadaccount.NewEntitlement(tc.mode, tc.allowance, tc.endsOn, tc.cap, today)
			if tc.wantErr != (err != nil) || (err != nil && !errors.Is(err, leadaccount.ErrInvalid)) {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
