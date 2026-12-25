package query

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// DayTotals is one member's activity over a range of business days, plus what is overdue now.
type DayTotals struct {
	activity.Counts
	OpenOverdueFollowUps int64
}

// MemberDayTotalsHandler sums the facts of named members over business days, for other modules.
type MemberDayTotalsHandler struct {
	facts  activity.Store
	offset int
}

// NewMemberDayTotalsHandler wires the handler.
func NewMemberDayTotalsHandler(facts activity.Store, offsetMinutes int) MemberDayTotalsHandler {
	if facts == nil {
		panic("query: NewMemberDayTotalsHandler requires a store")
	}
	return MemberDayTotalsHandler{facts: facts, offset: offsetMinutes}
}

// MemberDayTotals asks for named members' days; From and To are dates, both inclusive.
type MemberDayTotals struct {
	TenantID tenancy.ID
	Members  []string
	From, To time.Time
	AsOf     time.Time
}

// Handle answers every asked member, zeros included.
func (h MemberDayTotalsHandler) Handle(ctx context.Context, qry MemberDayTotals) (map[string]DayTotals, error) {
	tenantID, members, from, to, asOf := qry.TenantID, qry.Members, qry.From, qry.To, qry.AsOf
	out := make(map[string]DayTotals, len(members))
	if len(members) == 0 {
		return out, nil
	}
	facts, err := h.facts.ListByWindow(ctx, tenantID, expiry.DayStart(from, h.offset), expiry.DayStart(to.AddDate(0, 0, 1), h.offset))
	if err != nil {
		return nil, fmt.Errorf("analytics day_totals: facts: %w", err)
	}
	overdue, err := h.facts.CountOpenOverdue(ctx, tenantID, members, asOf)
	if err != nil {
		return nil, fmt.Errorf("analytics day_totals: overdue: %w", err)
	}
	for _, m := range members {
		out[m] = DayTotals{OpenOverdueFollowUps: overdue[m]}
	}
	for _, d := range activity.Tally(facts, h.offset, from, to.AddDate(0, 0, 1), expiry.BusinessDay(asOf, h.offset)) {
		if !slices.Contains(members, d.MemberID) {
			continue
		}
		t := out[d.MemberID]
		t.Merge(d.Counts)
		out[d.MemberID] = t
	}
	return out, nil
}
