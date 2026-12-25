package leaveaccount

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

var now = time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)

func day(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func casual() leavetype.Snapshot {
	return leavetype.Snapshot{ID: "cl", Active: true, Rules: leavetype.Rules{Code: "CL", HalfDayAllowed: true}}
}

func granted(t *testing.T, halfDays int) *Account {
	t.Helper()
	a, err := New("a", "t", "m", 2026)
	require.NoError(t, err)
	a.Credit("g", "cl", Grant, halfDays, now)
	return a
}

func ask(id string, from, to string, halfDays int) Application {
	return Application{
		ID:       RequestID(id),
		Span:     Span{From: day(from), To: day(to), FromHalf: Full, ToHalf: Full},
		HalfDays: halfDays,
	}
}

func TestAccount_ApplyCountsPendingAgainstAvailable(t *testing.T) {
	t.Parallel()
	a := granted(t, 4)
	require.NoError(t, a.Apply(ask("1", "2026-07-06", "2026-07-07", 3), casual(), now))
	require.ErrorIs(t, a.Apply(ask("2", "2026-07-08", "2026-07-08", 2), casual(), now), ErrInsufficientBalance)

	unlimited := casual()
	unlimited.Unlimited = true
	require.NoError(t, a.Apply(ask("3", "2026-07-09", "2026-07-09", 2), unlimited, now))
}

func TestAccount_OverlapByHalfDays(t *testing.T) {
	t.Parallel()
	a := granted(t, 20)
	morning := ask("1", "2026-07-06", "2026-07-06", 1)
	morning.Span.ToHalf = FirstHalf
	require.NoError(t, a.Apply(morning, casual(), now))

	afternoon := ask("2", "2026-07-06", "2026-07-06", 1)
	afternoon.Span.FromHalf = SecondHalf
	require.NoError(t, a.Apply(afternoon, casual(), now))

	other := casual()
	other.ID = "sl"
	other.Unlimited = true
	require.ErrorIs(t, a.Apply(ask("3", "2026-07-03", "2026-07-06", 4), other, now), ErrOverlaps)
}

func TestAccount_ApproveAndCancel(t *testing.T) {
	t.Parallel()
	a := granted(t, 6)
	require.NoError(t, a.Apply(ask("1", "2026-07-06", "2026-07-07", 4), casual(), now))
	require.ErrorIs(t, a.Approve("1", casual(), "m", now), ErrSelfDecision)
	require.NoError(t, a.Approve("1", casual(), "boss", now))
	require.Equal(t, 2, a.Balance("cl").AvailableHalfDays)

	started := Canceller{By: "m", Today: day("2026-07-06")}
	require.ErrorIs(t, a.Cancel("1", started, now), ErrLeaveStarted)
	approver := Canceller{By: "boss", Approver: true, Today: day("2026-07-06")}
	require.ErrorIs(t, a.Cancel("1", approver, now), ErrReason)
	approver.Reason = "called back"
	require.NoError(t, a.Cancel("1", approver, now))
	require.Equal(t, 6, a.Balance("cl").AvailableHalfDays)
}

func TestAccount_ApproveRechecksTheBalance(t *testing.T) {
	t.Parallel()
	a := granted(t, 8)
	require.NoError(t, a.Apply(ask("1", "2026-07-06", "2026-07-07", 4), casual(), now))
	require.NoError(t, a.Apply(ask("2", "2026-07-08", "2026-07-09", 4), casual(), now))
	require.NoError(t, a.Adjust("e", "cl", -2, "correction", "hr", now))
	require.NoError(t, a.Approve("1", casual(), "boss", now))
	require.ErrorIs(t, a.Approve("2", casual(), "boss", now), ErrInsufficientBalance)
}

func TestAccount_CreditOnce(t *testing.T) {
	t.Parallel()
	a := granted(t, 24)
	require.False(t, a.Credit("g2", "cl", Grant, 24, now))
	require.True(t, a.Credit("c", "cl", CarryForward, 4, now))
	require.Equal(t, 28, a.Balance("cl").AvailableHalfDays)
}

func TestAccount_NobodyAdjustsTheirOwnBalance(t *testing.T) {
	t.Parallel()
	a := granted(t, 4)
	require.ErrorIs(t, a.Adjust("e", "cl", 2, "extra", "m", now), ErrSelfDecision)
	require.NoError(t, a.Adjust("e", "cl", 2, "extra", "boss", now))
}

func TestCount(t *testing.T) {
	t.Parallel()
	cal := workdaypolicy.Calendar{Policy: workdaypolicy.Defaults(), Holidays: map[string]string{"2026-07-07": "Fair"}}
	// Fri 3 Jul noon to Wed 8 Jul: Fri 1, Sat 2, Sun off, Mon 2, Tue holiday, Wed 2.
	year, n, err := Count(cal, Span{From: day("2026-07-03"), To: day("2026-07-08"), FromHalf: SecondHalf, ToHalf: Full})
	require.NoError(t, err)
	require.Equal(t, 2026, year)
	require.Equal(t, 7, n)

	_, _, err = Count(cal, Span{From: day("2027-03-30"), To: day("2027-04-02"), FromHalf: Full, ToHalf: Full})
	require.ErrorIs(t, err, ErrCrossesLeaveYear)
}

func TestProRataHalfDays(t *testing.T) {
	t.Parallel()
	start := day("2026-04-01")
	for _, c := range []struct {
		quota      int
		registered string
		want       int
	}{
		{24, "2026-03-20", 24},
		{24, "2026-04-01", 24},
		{24, "2026-12-10", 8},
		{24, "2026-12-16", 6},
		{15, "2026-11-02", 6},
		{24, "2027-03-20", 0},
	} {
		require.Equal(t, c.want, ProRataHalfDays(c.quota, start, day(c.registered)), c.registered)
	}
}
