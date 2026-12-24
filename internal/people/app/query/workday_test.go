package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

type defaultPolicy struct{}

func (defaultPolicy) GetByID(_ context.Context, tenantID tenancy.ID) (*workdaypolicy.Policy, error) {
	return workdaypolicy.New(tenantID)
}

type ranged struct{ from, to time.Time }

func (r *ranged) ListInRange(_ context.Context, _ tenancy.ID, from, to time.Time) ([]*holiday.Holiday, error) {
	r.from, r.to = from, to
	return nil, nil
}

func TestGetWorkdayPolicyHandler(t *testing.T) {
	t.Parallel()
	v, err := query.NewGetWorkdayPolicyHandler(defaultPolicy{}).Handle(t.Context(), "t")
	if err != nil || v.Version != 0 || v.WorkStartMinute != workdaypolicy.Defaults().WorkStartMinute {
		t.Fatalf("defaults: %v %+v", err, v)
	}
}

// 20:00 UTC on 31 December is already the next year at +05:30.
func TestListHolidaysHandlerDefaultsToTheBusinessYear(t *testing.T) {
	t.Parallel()
	r := &ranged{}
	now := func() time.Time { return time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC) }
	if _, err := query.NewListHolidaysHandler(r, now, 330).Handle(t.Context(), query.ListHolidaysQuery{TenantID: "t"}); err != nil {
		t.Fatal(err)
	}
	if r.from.Year() != 2027 || r.to.Year() != 2027 {
		t.Fatalf("range %v..%v", r.from, r.to)
	}
}
