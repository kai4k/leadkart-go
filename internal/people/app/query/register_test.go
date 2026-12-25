package query

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/leaveaccount"
)

func TestSheetAddLeave_MarksHalfAndFullDays(t *testing.T) {
	t.Parallel()
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	row := func(from, to int, fromHalf, toHalf leaveaccount.Half) LeaveRow {
		r := LeaveRow{Member: "m"}
		r.Request.From, r.Request.To, r.Request.FromHalf, r.Request.ToHalf = day(from), day(to), fromHalf, toHalf
		return r
	}
	s := sheet{leave: map[string]leaveCover{}}
	s.addLeave(row(2, 4, leaveaccount.SecondHalf, leaveaccount.FirstHalf), "CL", day(1), day(31))
	s.addLeave(row(4, 4, leaveaccount.SecondHalf, leaveaccount.SecondHalf), "SL", day(1), day(31))

	for d, want := range map[int]attendance.Leave{2: attendance.HalfLeave, 3: attendance.FullLeave, 4: attendance.FullLeave, 5: attendance.NoLeave} {
		if got := s.leave["m"+day(d).Format(time.DateOnly)].part; got != want {
			t.Errorf("day %d = %v, want %v", d, got, want)
		}
	}
}
