package activity

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

const ist = 330

func at(day, hour int) time.Time { return time.Date(2026, 4, day, hour, 0, 0, 0, time.UTC) }

func date(day int) time.Time { return at(day, 0) }

func TestTally_AnyOrderAndReplayGiveTheSameCounts(t *testing.T) {
	t.Parallel()
	facts := []Fact{
		{Kind: KindAssigned, Key: "a1", At: at(1, 1), MemberID: "bob", RefID: "lead1", PartyID: "lead1"},
		{Kind: KindCall, Key: "c1", At: at(2, 5), MemberID: "amy", RefID: "lead1", Detail: "connected"},
		{Kind: KindCall, Key: "c2", At: at(2, 6), MemberID: "amy", RefID: "lead1", Detail: "no_answer"},
		{Kind: KindStageTouch, Key: "s1", At: at(2, 7), MemberID: "amy", RefID: "lead1"},
		{Kind: KindConverted, Key: "lead1", At: at(2, 8), MemberID: "amy", RefID: "lead1"},
		{Kind: KindQuotation, Key: "q1", At: at(2, 9), MemberID: "amy", RefID: "q1", PartyID: "lead1"},
		{Kind: KindOrderBooked, Key: "o1:r1", At: at(2, 9), MemberID: "amy", RefID: "o1", PartyID: "lead1", Amount: 500},
		{Kind: KindOrderReopened, Key: "o1:r1", At: at(2, 10), RefID: "o1"},
		{Kind: KindOrderBooked, Key: "o1:r2", At: at(2, 11), MemberID: "amy", RefID: "o1", PartyID: "lead1", Amount: 700},
		{Kind: KindOrderBooked, Key: "o2:r1", At: at(2, 11), MemberID: "amy", RefID: "o2", PartyID: "lead1", Amount: 900},
		{Kind: KindOrderCancelled, Key: "o2", At: at(3, 1), RefID: "o2"},
		{Kind: KindInvoice, Key: "i1", At: at(3, 5), RefID: "o1", PartyID: "lead1", Amount: 600},
		{Kind: KindInvoice, Key: "i2", At: at(3, 6), RefID: "o1", PartyID: "lead1", Amount: 100},
		{Kind: KindCreditNote, Key: "n1", At: at(3, 7), RefID: "o1", PartyID: "lead1", Amount: 50},
		{Kind: KindReceipt, Key: "r1", At: at(3, 12), RefID: "o1", PartyID: "lead1", Amount: 300},
		{Kind: KindReceipt, Key: "r2", At: at(3, 12), PartyID: "lead1", Amount: 40}, // no order: the lead's assignee
		{Kind: KindReceipt, Key: "r3", At: at(3, 12), RefID: "o1", PartyID: "lead1", Amount: 999},
		{Kind: KindReceiptCancelled, Key: "r3", At: at(3, 13), PartyID: "lead1"},
		{Kind: KindReceipt, Key: "r4", At: at(3, 12), RefID: "o1", PartyID: "lead1", Amount: 888, Detail: DetailTransfer},
		{Kind: KindChequePaid, Key: "p1:1", At: at(3, 14), RefID: "o1", Amount: 200},
		{Kind: KindChequeReturned, Key: "p1:1", At: at(4, 1), RefID: "o1"},
	}
	want := []Day{
		{MemberID: "amy", Day: date(2), Counts: Counts{Calls: 2, CallsConnected: 1, LeadsTouched: 1, Conversions: 1, Quotations: 1, Orders: 1, OrdersPaise: 700}},
		{MemberID: "amy", Day: date(3), Counts: Counts{InvoicedPaise: 700, CreditedPaise: 50, CollectionsPaise: 500, NewCustomers: 1}},
		{MemberID: "amy", Day: date(4), Counts: Counts{CollectionsPaise: -200}},
		{MemberID: "bob", Day: date(3), Counts: Counts{CollectionsPaise: 40}},
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		got := slices.Clone(facts)
		rng.Shuffle(len(got), func(i, j int) { got[i], got[j] = got[j], got[i] })
		if days := Tally(got, ist, date(1), date(30), date(10)); !slices.Equal(days, want) {
			t.Fatalf("got %+v\nwant %+v", days, want)
		}
	}
}

func TestTally_FollowUps(t *testing.T) {
	t.Parallel()
	created := func(id string, due int) Fact {
		return Fact{Kind: KindReminder, Key: id, At: at(due, 5), MemberID: "amy", RefID: id}
	}
	facts := []Fact{
		created("onTime", 5), {Kind: KindReminderDone, Key: "onTime", At: at(5, 8), RefID: "onTime"},
		created("late", 5), {Kind: KindReminderDone, Key: "late", At: at(6, 8), RefID: "late"},
		created("dropped", 5), {Kind: KindReminderCancelled, Key: "dropped", At: at(4, 8), RefID: "dropped"},
		created("cancelledLate", 5), {Kind: KindReminderCancelled, Key: "cancelledLate", At: at(6, 8), RefID: "cancelledLate"},
		created("overdue", 5),
		created("open", 12),
		created("moved", 5),
		{Kind: KindReminderRescheduled, Key: "moved:2", At: at(14, 5), RefID: "moved", Amount: 2},
		{Kind: KindReminderRescheduled, Key: "moved:1", At: at(13, 5), RefID: "moved", Amount: 1},
		{Kind: KindReminderReassigned, Key: "moved:3", At: at(4, 5), MemberID: "bob", RefID: "moved", Amount: 3},
	}
	want := []Day{
		{MemberID: "amy", Day: date(5), Counts: Counts{FollowupsDue: 4, FollowupsOnTime: 1, FollowupsLate: 1, FollowupsMissed: 2}},
		{MemberID: "amy", Day: date(12), Counts: Counts{FollowupsDue: 1}},
		{MemberID: "bob", Day: date(14), Counts: Counts{FollowupsDue: 1}},
	}
	if got := Tally(facts, ist, date(1), date(30), date(10)); !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestTally_DaysAreTheCompanysBusinessDays(t *testing.T) {
	t.Parallel()
	// 20:00 UTC on the 1st is the 2nd in India
	got := Tally([]Fact{{Kind: KindQuotation, Key: "q", At: at(1, 20), MemberID: "amy"}}, ist, date(2), date(3), date(3))
	if len(got) != 1 || !got[0].Day.Equal(date(2)) {
		t.Fatalf("got %+v", got)
	}
}
