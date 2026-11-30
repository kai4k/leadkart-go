package cheque_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
)

func day(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func input() cheque.NewInput {
	return cheque.NewInput{
		ID: "c1", TenantID: "t1", CustomerLeadID: "l1", Number: "004521", DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos",
		AmountPaise: 100000, ChequeDate: day("2026-12-10"), ReceivedOn: day("2026-12-01"), CreatedBy: "m1", Now: day("2026-12-01"),
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustNew(t *testing.T, mod func(*cheque.NewInput)) *cheque.Cheque {
	t.Helper()
	in := input()
	if mod != nil {
		mod(&in)
	}
	c, err := cheque.New(in)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestNew(t *testing.T) {
	t.Parallel()
	bad := map[string]func(*cheque.NewInput){
		"five digit number":   func(in *cheque.NewInput) { in.Number = "45210" },
		"letters in number":   func(in *cheque.NewInput) { in.Number = "00452A" },
		"no bank":             func(in *cheque.NewInput) { in.DraweeBank = "  " },
		"bad IFSC":            func(in *cheque.NewInput) { in.DraweeIFSC = "HDFC123" },
		"bad MICR":            func(in *cheque.NewInput) { in.DraweeMICR = "12345" },
		"zero amount":         func(in *cheque.NewInput) { in.AmountPaise = 0 },
		"no drawer":           func(in *cheque.NewInput) { in.DrawerName = "" },
		"allocations too big": func(in *cheque.NewInput) { in.Allocations = []cheque.Allocation{{OrderID: "o1", AmountPaise: 100001}} },
		"order twice": func(in *cheque.NewInput) {
			in.Allocations = []cheque.Allocation{{OrderID: "o1", AmountPaise: 1}, {OrderID: "o1", AmountPaise: 1}}
		},
	}
	for name, mod := range bad {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := input()
			mod(&in)
			if _, err := cheque.New(in); !errors.Is(err, cheque.ErrInvalid) && !errors.Is(err, cheque.ErrAllocationExceeds) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	t.Run("received after it went stale", func(t *testing.T) {
		t.Parallel()
		in := input()
		in.ReceivedOn = day("2027-03-11")
		if _, err := cheque.New(in); !errors.Is(err, cheque.ErrStale) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a post-dated cheque with part allocated", func(t *testing.T) {
		t.Parallel()
		c := mustNew(t, func(in *cheque.NewInput) { in.Allocations = []cheque.Allocation{{OrderID: "o1", AmountPaise: 40000}} })
		if !c.IsPostDated() || c.State() != cheque.StateInHand || c.UnallocatedPaise() != 60000 {
			t.Fatalf("post-dated=%v state=%s unallocated=%d", c.IsPostDated(), c.State(), c.UnallocatedPaise())
		}
	})
}

func TestDeposit_DateRules(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		today string
		want  error
	}{
		"before its date":        {"2026-12-09", cheque.ErrNotDue},
		"on its date":            {"2026-12-10", nil},
		"the last valid day":     {"2027-03-10", nil},
		"the day after it stale": {"2027-03-11", cheque.ErrStale},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := mustNew(t, nil).Deposit(day(tc.today))
			if !errors.Is(err, tc.want) && (err != nil || tc.want != nil) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// FreshFrom is the earliest cheque date still presentable on a day: the boundary of the stale rule,
// including the month ends Go normalises (31 Jan + 3 months is 1 May).
func TestFreshFrom_IsTheStaleBoundary(t *testing.T) {
	t.Parallel()
	for _, today := range []string{"2027-03-10", "2027-05-01", "2027-04-30", "2027-02-28", "2026-12-31", "2027-03-01"} {
		t.Run(today, func(t *testing.T) {
			t.Parallel()
			d := day(today)
			from := cheque.FreshFrom(d)
			fresh := mustNew(t, func(in *cheque.NewInput) { in.ChequeDate, in.ReceivedOn = from, from })
			if err := fresh.Deposit(d); err != nil {
				t.Fatalf("a cheque dated %s is presentable on %s: %v", from.Format(time.DateOnly), today, err)
			}
			prev := from.AddDate(0, 0, -1)
			stale := mustNew(t, func(in *cheque.NewInput) { in.ChequeDate, in.ReceivedOn = prev, prev })
			if err := stale.Deposit(d); !errors.Is(err, cheque.ErrStale) {
				t.Fatalf("a cheque dated %s is stale on %s: %v", prev.Format(time.DateOnly), today, err)
			}
		})
	}
}

func TestLifecycle(t *testing.T) {
	t.Parallel()
	c := mustNew(t, nil)
	if err := c.Clear(day("2026-12-11")); !errors.Is(err, cheque.ErrInvalidTransition) {
		t.Fatalf("clear of an in-hand cheque: %v", err)
	}
	if err := c.Deposit(day("2026-12-10")); err != nil {
		t.Fatal(err)
	}
	if err := c.Deposit(day("2026-12-10")); !errors.Is(err, cheque.ErrInvalidTransition) {
		t.Fatalf("second deposit: %v", err)
	}
	if err := c.Bounce(cheque.BounceInput{On: day("2026-12-12"), Reason: "mystery", MemoReceivedOn: day("2026-12-12")}); !errors.Is(err, cheque.ErrInvalid) {
		t.Fatalf("unknown reason: %v", err)
	}
	if err := c.Bounce(cheque.BounceInput{On: day("2026-12-12"), Reason: cheque.ReasonInsufficientFunds, MemoReceivedOn: day("2026-12-12"), BankChargePaise: 500}); err != nil {
		t.Fatal(err)
	}
	r := c.Returns()
	if len(r) != 1 || !r[0].S138Eligible || r[0].Presentation != 1 {
		t.Fatalf("returns = %+v", r)
	}
	if err := c.Allocate(nil, "m1"); err != nil {
		t.Fatalf("a bounced cheque's allocations stay editable: %v", err)
	}
	if err := c.Represent(day("2026-12-20"), "m1"); err != nil {
		t.Fatal(err)
	}
	if c.State() != cheque.StateInHand || c.Presentations() != 2 {
		t.Fatalf("state=%s presentations=%d", c.State(), c.Presentations())
	}
	if err := c.Deposit(day("2026-12-21")); err != nil {
		t.Fatal(err)
	}
	if err := c.Clear(day("2026-12-20")); !errors.Is(err, cheque.ErrInvalid) {
		t.Fatalf("cleared before deposited: %v", err)
	}
	if err := c.Clear(day("2026-12-22")); err != nil {
		t.Fatal(err)
	}
}

// After clearance only the unallocated rest can be allocated: the cleared lines are fixed, and the new
// lines are what the handler pays at once (RCV-I1). Who allocated a line is kept while it is unchanged.
func TestAllocate_AfterClearanceOnlyTheRest(t *testing.T) {
	t.Parallel()
	c := mustNew(t, func(in *cheque.NewInput) { in.Allocations = []cheque.Allocation{{OrderID: "o1", AmountPaise: 60000}} })
	must(t, c.Deposit(day("2026-12-10")))
	must(t, c.Clear(day("2026-12-11")))
	before := c.Allocations()
	if before[0].By != "m1" {
		t.Fatalf("the recorder allocated the first line: %+v", before)
	}
	for name, allocs := range map[string][]cheque.Allocation{
		"lower a cleared line": {{OrderID: "o1", AmountPaise: 50000}},
		"raise a cleared line": {{OrderID: "o1", AmountPaise: 70000}},
		"drop a cleared line":  {{OrderID: "o2", AmountPaise: 40000}},
		"move it to another":   {},
	} {
		if err := c.Allocate(allocs, "m2"); !errors.Is(err, cheque.ErrClearedLineFixed) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if err := c.Allocate([]cheque.Allocation{{OrderID: "o1", AmountPaise: 60000}, {OrderID: "o2", AmountPaise: 40001}}, "m2"); !errors.Is(err, cheque.ErrAllocationExceeds) {
		t.Fatalf("more than the rest: %v", err)
	}
	must(t, c.Allocate([]cheque.Allocation{{OrderID: "o1", AmountPaise: 60000}, {OrderID: "o2", AmountPaise: 40000}}, "m2"))
	added := c.AddedLines(before)
	if len(added) != 1 || added[0].OrderID != "o2" || added[0].By != "m2" || c.UnallocatedPaise() != 0 {
		t.Fatalf("added = %+v, unallocated = %d", added, c.UnallocatedPaise())
	}
	for _, a := range c.Allocations() {
		if a.OrderID == "o1" && a.By != "m1" {
			t.Fatalf("the unchanged line keeps who allocated it: %+v", a)
		}
	}
	// a settled or handed-back cheque's allocations are fixed outright
	d := mustNew(t, nil)
	must(t, d.ReturnToDrawer(day("2026-12-02"), "paid by UPI"))
	if err := d.Allocate(nil, "m2"); !errors.Is(err, cheque.ErrInvalidTransition) {
		t.Fatalf("handed back: %v", err)
	}
}

// The customer charge of a bounce is fixed on one order when it is recorded (RCV-I3): one of the orders
// the cheque pays; a charge with no order is refused; no charge needs no order.
func TestBounce_ChargeIsFixedOnAnOrder(t *testing.T) {
	t.Parallel()
	bounce := func(c *cheque.Cheque, charge int64, order string) error {
		must(t, c.Deposit(day("2026-12-10")))
		return c.Bounce(cheque.BounceInput{On: day("2026-12-12"), Reason: cheque.ReasonInsufficientFunds, MemoReceivedOn: day("2026-12-12"),
			CustomerChargePaise: charge, ChargedOrderID: order, By: "m1"})
	}
	if err := bounce(mustNew(t, nil), 500, ""); !errors.Is(err, cheque.ErrChargeNeedsOrder) {
		t.Fatalf("a charge with no order: %v", err)
	}
	paysO1 := func(in *cheque.NewInput) { in.Allocations = []cheque.Allocation{{OrderID: "o1", AmountPaise: 100}} }
	if err := bounce(mustNew(t, paysO1), 500, "o9"); !errors.Is(err, cheque.ErrInvalid) {
		t.Fatalf("a charge on an order the cheque does not pay: %v", err)
	}
	c := mustNew(t, paysO1)
	must(t, bounce(c, 500, "o1"))
	must(t, c.Allocate(nil, "m1"))
	if got := c.Returns()[0]; got.ChargedOrderID != "o1" || got.RecordedBy != "m1" {
		t.Fatalf("the charge stays on its order after re-allocation: %+v", got)
	}
	free := mustNew(t, nil)
	must(t, bounce(free, 0, "o1"))
	if free.Returns()[0].ChargedOrderID != "" {
		t.Fatal("no charge, no charged order")
	}
	open := mustNew(t, nil)
	must(t, bounce(open, 500, "o7"))
	if open.Returns()[0].ChargedOrderID != "o7" {
		t.Fatal("a cheque that pays no order takes the order the caller names")
	}
}

func TestRepresent_StaleAndReturnToDrawer(t *testing.T) {
	t.Parallel()
	c := mustNew(t, nil)
	must(t, c.Deposit(day("2026-12-10")))
	must(t, c.Bounce(cheque.BounceInput{On: day("2026-12-12"), Reason: cheque.ReasonTechnical, MemoReceivedOn: day("2026-12-12")}))
	if c.Returns()[0].S138Eligible {
		t.Fatal("a technical return is not s.138 eligible")
	}
	if err := c.Represent(day("2027-03-11"), "m1"); !errors.Is(err, cheque.ErrStale) {
		t.Fatalf("stale re-present: %v", err)
	}

	d := mustNew(t, nil)
	if err := d.ReturnToDrawer(day("2026-12-02"), " "); !errors.Is(err, cheque.ErrInvalid) {
		t.Fatalf("reason required: %v", err)
	}
	if err := d.ReturnToDrawer(day("2026-12-02"), "customer paid by UPI"); err != nil || d.State() != cheque.StateReturned {
		t.Fatalf("state=%s err=%v", d.State(), err)
	}
}

func TestNoticeAndSettle(t *testing.T) {
	t.Parallel()
	c := mustNew(t, nil)
	must(t, c.Deposit(day("2026-12-10")))
	if err := c.SendNotice(day("2026-12-15"), nil, "m1"); !errors.Is(err, cheque.ErrInvalidTransition) {
		t.Fatalf("notice for a deposited cheque: %v", err)
	}
	must(t, c.Bounce(cheque.BounceInput{On: day("2026-12-12"), Reason: cheque.ReasonPaymentStopped, MemoReceivedOn: day("2026-12-12")}))
	served := day("2026-12-16")
	if err := c.SendNotice(day("2026-12-18"), &served, "m1"); !errors.Is(err, cheque.ErrInvalid) {
		t.Fatalf("served before sent: %v", err)
	}
	if err := c.SendNotice(day("2026-12-15"), &served, "m1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Settle(day("2026-12-20"), "m1"); err != nil || c.Returns()[0].SettledOn == nil {
		t.Fatalf("settle: %v", err)
	}
	if c.State() != cheque.StateSettled {
		t.Fatalf("a settled bounce is no longer open: state = %s", c.State())
	}
	if err := c.Represent(day("2026-12-21"), "m1"); !errors.Is(err, cheque.ErrInvalidTransition) {
		t.Fatalf("re-present a settled cheque: %v", err)
	}
	tech := mustNew(t, nil)
	must(t, tech.Deposit(day("2026-12-10")))
	must(t, tech.Bounce(cheque.BounceInput{On: day("2026-12-12"), Reason: cheque.ReasonTechnical, MemoReceivedOn: day("2026-12-12")}))
	if err := tech.SendNotice(day("2026-12-15"), nil, "m1"); !errors.Is(err, cheque.ErrInvalid) {
		t.Fatalf("notice for a technical return: %v", err)
	}
}

// A filed complaint stops the clock at "complaint filed" instead of lapsing (RCV-M1): it needs a served
// notice and the complaint window to have opened.
func TestFileComplaint(t *testing.T) {
	t.Parallel()
	c := mustNew(t, nil)
	must(t, c.Deposit(day("2026-12-10")))
	must(t, c.Bounce(cheque.BounceInput{On: day("2026-12-12"), Reason: cheque.ReasonInsufficientFunds, MemoReceivedOn: day("2026-12-12")}))
	if err := c.FileComplaint(day("2027-01-30"), "m1"); !errors.Is(err, cheque.ErrInvalid) {
		t.Fatalf("no served notice yet: %v", err)
	}
	served := day("2026-12-20")
	must(t, c.SendNotice(day("2026-12-18"), &served, "m1"))
	if err := c.FileComplaint(day("2027-01-04"), "m1"); !errors.Is(err, cheque.ErrInvalid) {
		t.Fatalf("before the window opens (5 Jan): %v", err)
	}
	must(t, c.FileComplaint(day("2027-01-05"), "m1"))
	if got := cheque.ClockOf(c.Returns()[0], day("2027-03-01")); got.Stage != cheque.StageComplaintFiled {
		t.Fatalf("stage = %s: a filed case does not lapse", got.Stage)
	}
	evs := c.PullEvents()
	if filed, ok := evs[len(evs)-1].(cheque.ComplaintFiledEvent); !ok || filed.Presentation != 1 || filed.By != "m1" {
		t.Fatalf("event = %+v", evs[len(evs)-1])
	}
}

// A return memo can arrive after the cheque cleared: it bounces from cleared, the event says so (the
// handler then reverses the payments), and the cheque can be presented and cleared a second time.
func TestBounceAfterClearance(t *testing.T) {
	t.Parallel()
	c := mustNew(t, nil)
	must(t, c.Deposit(day("2026-12-10")))
	must(t, c.Clear(day("2026-12-11")))
	_ = c.PullEvents()
	must(t, c.Bounce(cheque.BounceInput{On: day("2026-12-14"), Reason: cheque.ReasonInsufficientFunds, MemoReceivedOn: day("2026-12-14"), By: "m1"}))
	if c.State() != cheque.StateBounced {
		t.Fatalf("state = %s", c.State())
	}
	evs := c.PullEvents()
	bounced, ok := evs[len(evs)-1].(cheque.BouncedEvent)
	if !ok || !bounced.AfterClearance || bounced.By != "m1" {
		t.Fatalf("event = %+v", evs)
	}
	must(t, c.Represent(day("2026-12-20"), "m1"))
	must(t, c.Deposit(day("2026-12-21")))
	must(t, c.Clear(day("2026-12-22")))
	if c.Presentations() != 2 {
		t.Fatalf("presentations = %d", c.Presentations())
	}
	// only a deposited or cleared cheque can come back
	in := mustNew(t, nil)
	if err := in.Bounce(cheque.BounceInput{On: day("2026-12-12"), Reason: cheque.ReasonTechnical, MemoReceivedOn: day("2026-12-12")}); !errors.Is(err, cheque.ErrInvalidTransition) {
		t.Fatalf("bounce of an in-hand cheque: %v", err)
	}
}

// Every step is dated on or after the fact it follows: the Section 138 clocks run from these dates.
func TestSteps_AreDatedInOrder(t *testing.T) {
	t.Parallel()
	bounced := func(t *testing.T) *cheque.Cheque {
		t.Helper()
		c := mustNew(t, nil)
		must(t, c.Deposit(day("2026-12-11")))
		must(t, c.Bounce(cheque.BounceInput{On: day("2026-12-14"), Reason: cheque.ReasonInsufficientFunds, MemoReceivedOn: day("2026-12-13")}))
		return c
	}
	for name, tc := range map[string]struct {
		step func(t *testing.T) error
	}{
		"deposited before it was received": {func(t *testing.T) error {
			c := mustNew(t, func(in *cheque.NewInput) { in.ChequeDate, in.ReceivedOn = day("2026-11-20"), day("2026-12-01") })
			return c.Deposit(day("2026-11-30"))
		}},
		"cleared before the deposit": {func(t *testing.T) error {
			c := mustNew(t, nil)
			must(t, c.Deposit(day("2026-12-11")))
			return c.Clear(day("2026-12-10"))
		}},
		"bounced before the deposit": {func(t *testing.T) error {
			c := mustNew(t, nil)
			must(t, c.Deposit(day("2026-12-11")))
			return c.Bounce(cheque.BounceInput{On: day("2026-12-10"), Reason: cheque.ReasonTechnical, MemoReceivedOn: day("2026-12-11")})
		}},
		"memo dated before the deposit": {func(t *testing.T) error {
			c := mustNew(t, nil)
			must(t, c.Deposit(day("2026-12-11")))
			return c.Bounce(cheque.BounceInput{On: day("2026-12-12"), Reason: cheque.ReasonTechnical, MemoReceivedOn: day("2026-12-10")})
		}},
		"returned after clearance before it cleared": {func(t *testing.T) error {
			c := mustNew(t, nil)
			must(t, c.Deposit(day("2026-12-11")))
			must(t, c.Clear(day("2026-12-13")))
			return c.Bounce(cheque.BounceInput{On: day("2026-12-12"), Reason: cheque.ReasonTechnical, MemoReceivedOn: day("2026-12-12")})
		}},
		"notice before the memo":         {func(t *testing.T) error { return bounced(t).SendNotice(day("2026-12-12"), nil, "m1") }},
		"settled before the bounce":      {func(t *testing.T) error { return bounced(t).Settle(day("2026-12-13"), "m1") }},
		"re-presented before the bounce": {func(t *testing.T) error { return bounced(t).Represent(day("2026-12-13"), "m1") }},
		"handed back before it was received": {func(t *testing.T) error {
			return mustNew(t, nil).ReturnToDrawer(day("2026-11-30"), "paid by UPI")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := tc.step(t); !errors.Is(err, cheque.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
	// the same days are fine
	c := bounced(t)
	must(t, c.SendNotice(day("2026-12-13"), nil, "m1"))
	must(t, c.Settle(day("2026-12-14"), "m1"))
}

func TestClockOf(t *testing.T) {
	t.Parallel()
	memo := day("2026-12-12")
	ret := cheque.Return{S138Eligible: true, MemoReceivedOn: memo}
	served := day("2027-01-05")
	sent := day("2027-01-03")
	filed := day("2027-02-01")
	settled := day("2027-01-10")

	cases := map[string]struct {
		mod   func(*cheque.Return)
		today string
		stage cheque.Stage
		due   string // the running deadline, "" when none
	}{
		"notice pending, 30 days from the memo":   {func(*cheque.Return) {}, "2026-12-20", cheque.StageNoticePending, "2027-01-11"},
		"the last day to send the notice":         {func(*cheque.Return) {}, "2027-01-11", cheque.StageNoticePending, "2027-01-11"},
		"notice window missed":                    {func(*cheque.Return) {}, "2027-01-12", cheque.StageLapsed, "2027-01-11"},
		"notice sent, service date unknown":       {func(r *cheque.Return) { r.NoticeSentOn = &sent }, "2027-01-04", cheque.StageAwaitingService, ""},
		"served: 15 days to pay":                  {func(r *cheque.Return) { r.NoticeSentOn, r.NoticeServedOn = &sent, &served }, "2027-01-10", cheque.StagePaymentWindow, "2027-01-20"},
		"the last day to pay":                     {func(r *cheque.Return) { r.NoticeSentOn, r.NoticeServedOn = &sent, &served }, "2027-01-20", cheque.StagePaymentWindow, "2027-01-20"},
		"unpaid: one month to file the complaint": {func(r *cheque.Return) { r.NoticeSentOn, r.NoticeServedOn = &sent, &served }, "2027-01-21", cheque.StageComplaintWindow, "2027-02-20"},
		"complaint window missed":                 {func(r *cheque.Return) { r.NoticeSentOn, r.NoticeServedOn = &sent, &served }, "2027-02-21", cheque.StageLapsed, ""},
		"settled stops the clock":                 {func(r *cheque.Return) { r.NoticeSentOn, r.NoticeServedOn, r.SettledOn = &sent, &served, &settled }, "2027-01-21", cheque.StageSettled, ""},
		"complaint filed":                         {func(r *cheque.Return) { r.NoticeSentOn, r.NoticeServedOn, r.ComplaintFiledOn = &sent, &served, &filed }, "2027-02-02", cheque.StageComplaintFiled, ""},
		"technical return has no clock":           {func(r *cheque.Return) { r.S138Eligible = false }, "2026-12-20", cheque.StageNotEligible, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := ret
			tc.mod(&r)
			got := cheque.ClockOf(r, day(tc.today))
			if got.Stage != tc.stage {
				t.Fatalf("stage = %s, want %s", got.Stage, tc.stage)
			}
			if tc.due == "" {
				if got.NextDeadline != nil && got.Stage != cheque.StageLapsed {
					t.Fatalf("deadline = %v, want none", got.NextDeadline)
				}
				return
			}
			if got.NextDeadline == nil || got.NextDeadline.Format(time.DateOnly) != tc.due {
				t.Fatalf("deadline = %v, want %s", got.NextDeadline, tc.due)
			}
		})
	}
	left, ok := cheque.ClockOf(ret, day("2027-01-09")).DaysLeft(day("2027-01-09"))
	if !ok || left != 2 {
		t.Fatalf("days left = %d, %v", left, ok)
	}
}
