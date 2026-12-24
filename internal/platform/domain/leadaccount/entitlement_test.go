package leadaccount_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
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
		field     string // the field the refusal names; empty when accepted
	}{
		{"complimentary unlimited", leadaccount.ModeComplimentary, nil, nil, nil, ""},
		{"complimentary with every limit", leadaccount.ModeComplimentary, intp(50), dayp(2026, 12, 31), intp(5), ""},
		{"ends today is valid", leadaccount.ModeComplimentary, nil, dayp(2026, 12, 17), nil, ""},
		{"allowance zero", leadaccount.ModeComplimentary, intp(0), nil, nil, "allowance_total"},
		{"ends yesterday", leadaccount.ModeComplimentary, nil, dayp(2026, 12, 16), nil, "ends_on"},
		{"cap zero", leadaccount.ModeComplimentary, nil, nil, intp(0), "daily_cap"},
		{"allowance past the column", leadaccount.ModeComplimentary, intp(leadaccount.MaxCount + 1), nil, nil, "allowance_total"},
		{"cap past the column", leadaccount.ModeComplimentary, nil, nil, intp(leadaccount.MaxCount + 1), "daily_cap"},
		{"allowance at the bound", leadaccount.ModeComplimentary, intp(leadaccount.MaxCount), nil, nil, ""},
		{"paid carries no allowance", leadaccount.ModePaid, intp(5), nil, nil, "allowance_total"},
		{"paid carries no end date", leadaccount.ModePaid, nil, dayp(2026, 12, 31), nil, "ends_on"},
		{"paid carries no cap", leadaccount.ModePaid, nil, nil, intp(1), "daily_cap"},
		{"paid bare", leadaccount.ModePaid, nil, nil, nil, ""},
		{"unknown mode", leadaccount.PricingMode("free"), nil, nil, nil, "mode"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := leadaccount.NewEntitlement(tc.mode, tc.allowance, tc.endsOn, tc.cap, today)
			if tc.field == "" {
				if err != nil {
					t.Fatalf("err = %v, want accepted", err)
				}
				return
			}
			if fe, ok := fieldcheck.Of(err); !errors.Is(err, leadaccount.ErrInvalid) || !ok || fe.Field != tc.field {
				t.Fatalf("err = %v, want a refusal of %q", err, tc.field)
			}
		})
	}
}
