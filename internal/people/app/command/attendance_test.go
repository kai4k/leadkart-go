package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance/attendancetest"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

type defaultRules struct{}

func (defaultRules) GetByID(_ context.Context, tid tenancy.ID) (*workdaypolicy.Policy, error) {
	return workdaypolicy.New(tid)
}

func TestAttendance_StartAndEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	days := attendancetest.NewFakeRepository()
	var now time.Time
	clock := func() time.Time { return now }
	at := func(s string) {
		var err error
		now, err = time.Parse(time.RFC3339, s)
		require.NoError(t, err)
	}
	startDay := command.NewStartDayHandler(days, defaultRules{}, clock, func() attendance.ID { return "d1" }, 330)
	endDay := command.NewEndDayHandler(days, clock, 330)
	cmd := command.DayCommand{TenantID: "t", Member: "m"}

	at("2026-12-17T04:30:00Z") // 10:00 IST on the 17th
	require.ErrorIs(t, endDay.Handle(ctx, cmd), attendance.ErrNotStarted)
	require.NoError(t, startDay.Handle(ctx, cmd))
	require.ErrorIs(t, startDay.Handle(ctx, cmd), attendance.ErrAlreadyStarted)

	at("2026-12-18T00:40:00Z") // 06:10 IST the next day: too late to close the 17th
	require.ErrorIs(t, endDay.Handle(ctx, cmd), attendance.ErrNotStarted)
	at("2026-12-17T20:00:00Z") // 01:30 IST
	require.NoError(t, endDay.Handle(ctx, cmd))
	d, err := days.GetByID(ctx, "t", "d1")
	require.NoError(t, err)
	require.Equal(t, 930, d.Snapshot().WorkedMinutes)
	require.Equal(t, "2026-12-17", d.Snapshot().BusinessDate.Format(time.DateOnly))
	require.ErrorIs(t, endDay.Handle(ctx, cmd), attendance.ErrAlreadyEnded)
}
