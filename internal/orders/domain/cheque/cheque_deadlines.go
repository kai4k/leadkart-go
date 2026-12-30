package cheque

import "time"

// Stage is where a Section 138 NI Act case stands.
type Stage string

// The stages, in order. Only the deadlines of [Clock] can be red; see [Clock.DaysLeft].
const (
	StageNotEligible     Stage = "not_eligible"
	StageNoticePending   Stage = "notice_pending"   // memo in, notice not sent: due memo + 30 days
	StageAwaitingService Stage = "awaiting_service" // notice sent, service date not known
	StagePaymentWindow   Stage = "payment_window"   // served: the drawer has 15 days to pay
	StageComplaintWindow Stage = "complaint_window" // 15 days passed unpaid: one month to file
	StageComplaintFiled  Stage = "complaint_filed"
	StageSettled         Stage = "settled"
	StageLapsed          Stage = "lapsed" // a deadline passed with nothing filed
)

// Clock is the derived legal clock of one return. It is never stored: it is recomputed from the
// facts (memo date, notice dates, settlement) on every read.
type Clock struct {
	Stage Stage
	// NoticeDueBy is memo + 30 days. PaymentDueBy is service + 15 days. The complaint window runs
	// from the day after PaymentDueBy to one month after it. Nil until the date they follow exists.
	NoticeDueBy    time.Time
	PaymentDueBy   *time.Time
	ComplaintFrom  *time.Time
	ComplaintBy    *time.Time
	NextDeadline   *time.Time // the deadline now running, nil once stopped
	NextDeadlineOf Deadline   // which deadline it is
}

// Deadline names the deadline of a legal clock that is running.
type Deadline string

// The deadlines, in the order they come.
const (
	DeadlineNone      Deadline = ""
	DeadlineNotice    Deadline = "notice"
	DeadlinePayment   Deadline = "payment"
	DeadlineComplaint Deadline = "complaint"
)

// DaysLeft is whole days from today to the running deadline (negative when past), and false when
// no deadline is running.
func (c Clock) DaysLeft(today time.Time) (int, bool) {
	if c.NextDeadline == nil {
		return 0, false
	}
	return int(c.NextDeadline.Sub(today) / (24 * time.Hour)), true
}

// ClockOf derives the legal clock of a return on day today.
func ClockOf(r Return, today time.Time) Clock {
	c := Clock{Stage: StageNotEligible}
	if !r.S138Eligible {
		return c
	}
	c.NoticeDueBy = NoticeDueBy(r.MemoReceivedOn)
	set := func(t time.Time, of Deadline) {
		c.NextDeadline, c.NextDeadlineOf = &t, of
	}
	switch {
	case r.SettledOn != nil:
		c.Stage = StageSettled
		return c
	case r.ComplaintFiledOn != nil:
		c.Stage = StageComplaintFiled
		return c
	case r.NoticeSentOn == nil:
		c.Stage = StageNoticePending
		set(c.NoticeDueBy, DeadlineNotice)
		if today.After(c.NoticeDueBy) {
			c.Stage = StageLapsed
		}
		return c
	case r.NoticeServedOn == nil:
		c.Stage = StageAwaitingService
		return c
	}
	pay := r.NoticeServedOn.AddDate(0, 0, 15)
	from := pay.AddDate(0, 0, 1)
	by := pay.AddDate(0, 1, 0)
	c.PaymentDueBy, c.ComplaintFrom, c.ComplaintBy = &pay, &from, &by
	switch {
	case !today.After(pay):
		c.Stage = StagePaymentWindow
		set(pay, DeadlinePayment)
	case !today.After(by):
		c.Stage = StageComplaintWindow
		set(by, DeadlineComplaint)
	default:
		c.Stage = StageLapsed
	}
	return c
}

// NoticeDueBy is the last day to send the section 138 demand notice: memo + 30 days.
func NoticeDueBy(memoReceivedOn time.Time) time.Time { return memoReceivedOn.AddDate(0, 0, 30) }
