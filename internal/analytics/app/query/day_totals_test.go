package query

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

type dayFacts struct {
	activity.Store
	facts []activity.Fact
}

func (s dayFacts) ListByWindow(context.Context, tenancy.ID, time.Time, time.Time) ([]activity.Fact, error) {
	return s.facts, nil
}

func (s dayFacts) GetEarliestAt(context.Context, tenancy.ID) (time.Time, error) {
	var first time.Time
	for _, f := range s.facts {
		if first.IsZero() || f.At.Before(first) {
			first = f.At
		}
	}
	return first, nil
}

func (dayFacts) CountOpenOverdue(context.Context, tenancy.ID, []string, time.Time) (map[string]int64, error) {
	return map[string]int64{"a": 2}, nil
}

func TestMemberDayTotals_SumsOnlyTheAskedMembersAndAnswersZeros(t *testing.T) {
	t.Parallel()
	day := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)
	done := func(key, member string) activity.Fact {
		return activity.Fact{Kind: activity.KindTaskDone, Key: key, MemberID: member, At: day.Add(6 * time.Hour)}
	}
	h := NewMemberDayTotalsHandler(dayFacts{facts: []activity.Fact{done("1", "a"), done("2", "a"), done("3", "other")}}, 330)

	got, err := h.Handle(t.Context(), MemberDayTotals{
		TenantID: "t", Members: []string{"a", "b"}, From: day, To: day, AsOf: day.Add(12 * time.Hour),
	})

	require.NoError(t, err)
	require.Len(t, got, 2)
	require.EqualValues(t, 2, got["a"].TasksCompleted)
	require.EqualValues(t, 2, got["a"].OpenOverdueFollowUps)
	require.Zero(t, got["b"])
}
