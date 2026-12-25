package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ReportPeriod is a report's days and the instants they cover on the company's clock.
type ReportPeriod struct {
	Period        reportperiod.Period
	Start, End    time.Time // half-open
	OffsetMinutes int
}

// PeriodOf places the period on the company's business day.
func PeriodOf(ctx context.Context, tid tenancy.ID, p reportperiod.Period, policy GetPolicyHandler) (ReportPeriod, error) {
	v, err := policy.Handle(ctx, GetPolicyQuery{TenantID: tid})
	if err != nil {
		return ReportPeriod{}, fmt.Errorf("report period: %w", err)
	}
	off := v.Policy.Expiry.BusinessDayUTCOffsetMinutes
	start, end := p.Instants(off)
	return ReportPeriod{Period: p, Start: start, End: end, OffsetMinutes: off}, nil
}
