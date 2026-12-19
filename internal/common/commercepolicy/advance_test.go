package commercepolicy_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
)

func TestAdvanceRequired(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mode  string
		value int64
		total int64
		want  int64
	}{
		"none":                  {commercepolicy.AdvanceNone, 0, 100000, 0},
		"any amount":            {commercepolicy.AdvanceAnyAmount, 0, 100000, 1},
		"percent rounds up":     {commercepolicy.AdvancePercent, 2500, 100001, 25001},
		"percent in full":       {commercepolicy.AdvancePercent, 10000, 100001, 100001},
		"percent of a huge sum": {commercepolicy.AdvancePercent, 10000, 1 << 62, 1 << 62},
		"fixed above the total": {commercepolicy.AdvanceFixed, 500000, 100000, 100000},
		"fixed below the total": {commercepolicy.AdvanceFixed, 50000, 100000, 50000},
		"none, nothing owed":    {commercepolicy.AdvanceNone, 0, 0, 0},
		"any, nothing owed":     {commercepolicy.AdvanceAnyAmount, 0, 0, 0},
		"percent, nothing owed": {commercepolicy.AdvancePercent, 2500, 0, 0},
		"fixed, nothing owed":   {commercepolicy.AdvanceFixed, 50000, 0, 0},
		"a negative total":      {commercepolicy.AdvanceFixed, 50000, -1, 0},
	} {
		got := commercepolicy.AdvanceRequiredPaise(commercepolicy.Payment{AdvanceMode: tc.mode, AdvanceValue: tc.value}, tc.total)
		if got != tc.want {
			t.Errorf("%s: required = %d, want %d", name, got, tc.want)
		}
	}
}

func TestDefault_CreditSaleIsProtected(t *testing.T) {
	t.Parallel()
	d := commercepolicy.Default()
	if d.Payment.AdvanceMode != commercepolicy.AdvanceNone || d.Payment.AdvanceValue != 0 {
		t.Errorf("advance default = %s %d, want none 0", d.Payment.AdvanceMode, d.Payment.AdvanceValue)
	}
	if !d.Credit.Enabled || d.Credit.DefaultLimitPaise != 0 || !d.Credit.BlockOnOverdue {
		t.Errorf("credit default = %+v, want enabled, no limit, block on overdue", d.Credit)
	}
	if errs := commercepolicy.Validate(d); len(errs) != 0 {
		t.Errorf("Validate(Default()) = %v", errs)
	}
}
