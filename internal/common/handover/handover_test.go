package handover_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/handover"
)

// book is a fake module: the leaver holds records, each move writes a history row (to whom), a bulk
// moves at most per records, and a receiver may be refused.
type book struct {
	held      int
	per       int
	history   []string // receiver of each moved record, in order
	refused   map[string]bool
	loads     map[string]handover.Load
	followers int
	failAfter int // the bulk call after which the delivery "crashes" (0: never)
	calls     int
	loadReads int
}

type crash struct{}

func (crash) Error() string { return "crash" }

func (b *book) MayReceive(_ context.Context, m string) (bool, error) { return !b.refused[m], nil }
func (b *book) Loads(_ context.Context, ms []string) (map[string]handover.Load, error) {
	b.loadReads++
	out := map[string]handover.Load{}
	for _, m := range ms {
		out[m] = b.loads[m]
	}
	return out, nil
}

func (b *book) Batch(_ context.Context, receivers []string) (handover.Batch, error) {
	out := handover.Batch{Moved: len(b.history)}
	for _, r := range b.history {
		if slices.Contains(receivers, r) {
			out.FirstReceiver = r
			break
		}
	}
	return out, nil
}

func (b *book) MoveSome(_ context.Context, to string) (int, int, error) {
	if b.refused[to] {
		return 0, b.held, handover.ErrIneligible
	}
	b.calls++
	n := min(b.per, b.held)
	for range n {
		b.history = append(b.history, to)
	}
	b.held -= n
	if b.failAfter > 0 && b.calls == b.failAfter {
		return 0, 0, crash{}
	}
	return n, b.held, nil
}

func (b *book) MoveFollowers(context.Context) error { b.followers = 0; return nil }
func (b *book) Left(context.Context) (int, error)   { return b.held + b.followers, nil }

func plan(to string) handover.Plan {
	return handover.Plan{ID: "h1", From: "leaver", To: to, Target: "lead", Manager: "lead", RequestedBy: "admin",
		Candidates: []string{"a", "b", "c"}}
}

// Auto gives the whole book to the candidate with the fewest open records; a tie goes to the one last
// given work longest ago (never first), then to the lowest id. One read of every candidate's load.
func TestRun_AutoPicksTheLightestThenLongestWaitingThenLowestID(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	b := &book{held: 12, per: 5, loads: map[string]handover.Load{
		"a": {Open: 3, LastAssignedAt: now}, "b": {Open: 3, LastAssignedAt: now.Add(-time.Hour)}, "c": {Open: 9},
	}}
	got, err := handover.Run(t.Context(), plan(handover.ChosenAuto), b)
	if err != nil {
		t.Fatal(err)
	}
	if got != (handover.Outcome{Chosen: handover.ChosenAuto, Receiver: "b", Assigned: 12}) || b.loadReads != 1 {
		t.Fatalf("outcome %+v, load reads %d", got, b.loadReads)
	}
}

// LVR-I5: a delivery that crashed after its first bulk has moved part of the book; the redelivery
// gives the rest to the SAME receiver (the batch's first history row), although that receiver is now
// the heaviest, and reports what the whole hand-over moved, not only its own share.
func TestRun_ARedeliveredAutoPlanKeepsTheFirstReceiverAndCountsTheWholeBatch(t *testing.T) {
	t.Parallel()
	b := &book{held: 12, per: 5, failAfter: 1, loads: map[string]handover.Load{"a": {Open: 1}, "b": {Open: 2}, "c": {Open: 3}}}
	if _, err := handover.Run(t.Context(), plan(handover.ChosenAuto), b); err == nil {
		t.Fatal("the first delivery should have crashed")
	}
	b.failAfter = 0
	b.loads["a"] = handover.Load{Open: 6} // a took 5: now the heaviest
	got, err := handover.Run(t.Context(), plan(handover.ChosenAuto), b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Receiver != "a" || got.Assigned != 12 || got.Remaining != 0 || slices.ContainsFunc(b.history, func(r string) bool { return r != "a" }) {
		t.Fatalf("outcome %+v, history %v: the book was split", got, b.history)
	}
	// a redelivery after everything moved still reports the whole hand-over
	again, err := handover.Run(t.Context(), plan(handover.ChosenAuto), b)
	if err != nil || again.Assigned != 12 || again.Receiver != "a" {
		t.Fatalf("a late redelivery: %+v %v", again, err)
	}
}

// LVR-M4: a named member who can no longer take the work hands it to the team lead, and the count is
// the batch's, across both receivers, never only the last receiver's share.
func TestRun_ANamedMemberWhoCannotTakeItFallsToTheTeamLeadAndTheCountIsTheBatchs(t *testing.T) {
	t.Parallel()
	p := plan(handover.ChosenMember)
	p.Target = "named"
	b := &book{held: 7, per: 3, history: []string{"named", "named"}, refused: map[string]bool{"named": true}}
	got, err := handover.Run(t.Context(), p, b)
	if err != nil {
		t.Fatal(err)
	}
	if got != (handover.Outcome{Chosen: handover.ChosenManager, Receiver: "lead", Assigned: 9}) {
		t.Fatalf("outcome %+v", got)
	}
}

// LVR-I4: a plan nobody can be stamped with, or a chain where nobody may take the work, is a terminal
// fallback result (the work stays and is counted), never an error that retries for ever.
func TestRun_NothingToStampOrNobodyToTakeItIsATerminalFallback(t *testing.T) {
	t.Parallel()
	unstamped := plan(handover.ChosenManager)
	unstamped.RequestedBy = ""
	nobody := plan(handover.ChosenManager)
	nobody.Target = ""
	refused := plan(handover.ChosenManager)
	for name, p := range map[string]handover.Plan{"no stamp": unstamped, "no target": nobody, "target refused": refused} {
		b := &book{held: 4, per: 10, refused: map[string]bool{"lead": name == "target refused"}}
		got, err := handover.Run(t.Context(), p, b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != (handover.Outcome{Chosen: handover.ChosenFallback, Remaining: 4}) || len(b.history) != 0 {
			t.Fatalf("%s: outcome %+v, history %v", name, got, b.history)
		}
	}
}

// What the leaver holds on someone else's record follows that record's owner, and what still cannot
// move is counted as left.
func TestRun_FollowersMoveAndWhatStaysIsCounted(t *testing.T) {
	t.Parallel()
	b := &book{held: 2, per: 10, followers: 3}
	got, err := handover.Run(t.Context(), plan(handover.ChosenManager), b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Remaining != 0 || got.Assigned != 2 || got.Receiver != "lead" {
		t.Fatalf("outcome %+v", got)
	}
}
