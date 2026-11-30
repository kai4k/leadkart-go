// Package handover is the one hand-over job of a leaver's records (ADR 0077), shared by every module
// that owns some of them (CRM: leads and their reminders; Tasks: open tasks). Identity plans the
// hand-over when the member is deactivated and puts the plan on the event; each module runs [Run]
// with its own [Mover] and reports the [Outcome] back. The receiver chain, the replay rule and the
// vocabulary of the result live here once, so the modules cannot drift apart.
//
// Replay-safe by construction: a bulk move takes only what the leaver still holds; a redelivered auto
// plan reuses the receiver of the batch's first history row instead of picking again (whoever is
// lightest NOW is not who took the first half of the book); and the counts are read from the batch's
// history rows, never summed in memory, so a redelivery that finds nothing left still reports what the
// hand-over moved.
//
// It is application-level (no domain, no I/O of its own): stdlib and google/uuid only.
package handover

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
)

// The kinds of work a hand-over moves: the wire values of the result's kind.
const (
	KindLeads = "leads"
	KindTasks = "tasks"
)

// How a receiver was chosen: the wire values of the result's chosen.
const (
	ChosenManager = "manager"
	ChosenMember  = "member"
	ChosenAuto    = "auto"
	// ChosenFallback: nobody in the chain could take the work when it ran (or the plan could not be
	// stamped with anyone): it stayed where it is, in the team lead's custody.
	ChosenFallback = "fallback"
)

// StallAfter bounds how long a hand-over may wait for a module's result: a small book moves in seconds
// and a large one (500 records per transaction) in well under a minute, so a kind that has not reported
// after a quarter of an hour has stopped (a dead-lettered event, a handler that cannot run), not slowed
// down. The hand-over then needs attention and may be retried (LVR-I4).
const StallAfter = 15 * time.Minute

// ErrIneligible is what a [Mover] answers when the receiver cannot take the work (they left, lost the
// permission or the caller's scope no longer reaches them): the chain moves on to the next receiver.
var ErrIneligible = errors.New("handover: the receiver cannot take the work")

// Plan is a deactivation's plan as one module receives it.
type Plan struct {
	// ID is the hand-over id: every history row of the move carries it as its batch id.
	ID string
	// From is the leaver.
	From string
	// To is manager, member or auto.
	To string
	// Target is the receiver for manager and member, and the fallback for auto ("": nobody may).
	Target string
	// Manager is the next receiver after a named member who can no longer take the work ("": nobody).
	Manager string
	// Candidates are the teammates auto picks the lightest-loaded from (identity resolved them).
	Candidates []string
	// RequestedBy is the admin who deactivated; OperatorPersonID the platform person when staff did.
	RequestedBy      string
	OperatorPersonID string
	// Reason is what every history row carries, as identity built it.
	Reason string
}

// Stamped reports whether the moves can be stamped with someone: the admin or the operator. A plan
// with neither is never moved (the leaver is never the stamp), and it is not retried either.
func (p Plan) Stamped() bool { return p.RequestedBy != "" || p.OperatorPersonID != "" }

// Load is one candidate's open work and when they were last given some (zero: never).
type Load struct {
	Open           int
	LastAssignedAt time.Time
}

// Batch is what the hand-over's history rows say so far: how many records they took from the leaver,
// and the receiver of the first of them among the plan's receivers ("" none yet).
type Batch struct {
	Moved         int
	FirstReceiver string
}

// Mover is what a module provides for one plan. Every method is one bounded statement or one bulk
// call; the tenant, the caller's reach and the stamp are bound when the module builds it.
type Mover interface {
	// MayReceive reports whether member may receive this kind of work now: active, holding the
	// permission to work it, inside the deactivating caller's write scope (re-checked when it moves).
	MayReceive(ctx context.Context, member string) (bool, error)
	// Loads is every candidate's load, in one read.
	Loads(ctx context.Context, members []string) (map[string]Load, error)
	// Batch reads the hand-over's history rows from the leaver; receivers bounds who counts as the
	// first receiver (the plan's own receivers, never someone a record followed elsewhere).
	Batch(ctx context.Context, receivers []string) (Batch, error)
	// MoveSome moves one bounded bulk of the leaver's records to receiver and answers how many it
	// moved and how many are still left to move; [ErrIneligible] when receiver cannot take them.
	MoveSome(ctx context.Context, receiver string) (moved, remaining int, err error)
	// MoveFollowers hands on what the leaver holds on someone else's record (a reminder or a task on a
	// lead another member owns): it follows that record's owner.
	MoveFollowers(ctx context.Context) error
	// Left is how many of the leaver's records stayed behind (what still waits for an owner).
	Left(ctx context.Context) (int, error)
}

// Outcome is what the module reports: how the receiver was chosen, who it is ("" when the work stayed),
// how many records the hand-over moved, and how many stayed behind.
type Outcome struct {
	Chosen    string
	Receiver  string
	Assigned  int
	Remaining int
}

// ResultIDs parses the ids every module's result event carries: the company, the leaver and the
// receiver (the nil UUID for "", the work stayed where it is).
func ResultIDs(tenant, from, receiver string) (tid, fromID, to uuid.UUID, err error) {
	parse := func(raw string) (uuid.UUID, error) {
		if raw == "" {
			return uuid.Nil, nil
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			return uuid.Nil, fmt.Errorf("handover: parse id %q: %w", raw, err)
		}
		return id, nil
	}
	if tid, err = parse(tenant); err != nil {
		return
	}
	if fromID, err = parse(from); err != nil {
		return
	}
	to, err = parse(receiver)
	return
}

// step is one receiver of the chain and how it was chosen.
type step struct{ chosen, receiver string }

// Run hands the leaver's records on as the plan says and returns the outcome to report. The chain is
// the plan's receiver (the named member, the team lead, or for auto the lightest-loaded candidate, or
// the receiver an earlier delivery already chose), then the team lead, then nothing: the work stays.
func Run(ctx context.Context, p Plan, m Mover) (Outcome, error) {
	if p.ID == "" || p.From == "" {
		return Outcome{}, errors.New("handover: plan id and leaver required")
	}
	out := Outcome{Chosen: ChosenFallback}
	if p.Stamped() {
		chain, err := receivers(ctx, p, m)
		if err != nil {
			return Outcome{}, err
		}
		for _, s := range chain {
			moved, err := tryMove(ctx, m, s.receiver)
			if err != nil {
				return Outcome{}, err
			}
			if moved {
				out.Chosen, out.Receiver = s.chosen, s.receiver
				break
			}
		}
		if err := m.MoveFollowers(ctx); err != nil {
			return Outcome{}, err
		}
	}
	b, err := m.Batch(ctx, nil)
	if err != nil {
		return Outcome{}, err
	}
	left, err := m.Left(ctx)
	if err != nil {
		return Outcome{}, err
	}
	out.Assigned, out.Remaining = b.Moved, left
	return out, nil
}

// tryMove moves everything to receiver; false when the receiver cannot take it.
func tryMove(ctx context.Context, m Mover, receiver string) (bool, error) {
	ok, err := m.MayReceive(ctx, receiver)
	if err != nil || !ok {
		return false, err
	}
	for {
		moved, remaining, err := m.MoveSome(ctx, receiver)
		if errors.Is(err, ErrIneligible) {
			return false, nil // left in between: the next receiver takes what is still here
		}
		if err != nil {
			return false, err
		}
		if remaining == 0 || moved == 0 {
			return true, nil
		}
	}
}

// receivers is the chain for the plan, without blanks or repeats.
func receivers(ctx context.Context, p Plan, m Mover) ([]step, error) {
	var chain []step
	switch p.To {
	case ChosenMember:
		chain = []step{{ChosenMember, p.Target}, {ChosenManager, p.Manager}}
	case ChosenAuto:
		first, err := autoPick(ctx, p, m)
		if err != nil {
			return nil, err
		}
		chain = []step{first, {ChosenManager, p.Target}}
	default:
		chain = []step{{ChosenManager, p.Target}}
	}
	out := make([]step, 0, len(chain))
	for _, s := range chain {
		if s.receiver != "" && s.receiver != p.From && !slices.ContainsFunc(out, func(o step) bool { return o.receiver == s.receiver }) {
			out = append(out, s)
		}
	}
	return out, nil
}

// autoPick is auto's receiver: the one an earlier delivery of this hand-over already gave records to
// (the batch's first history row), else the candidate with the fewest open records, then the one
// last given work longest ago (never = longest), then the lowest id. Nobody: the team lead.
func autoPick(ctx context.Context, p Plan, m Mover) (step, error) {
	cands := make([]string, 0, len(p.Candidates))
	for _, c := range p.Candidates {
		if c != "" && c != p.From && !slices.Contains(cands, c) {
			cands = append(cands, c)
		}
	}
	b, err := m.Batch(ctx, append(slices.Clone(cands), p.Target))
	if err != nil {
		return step{}, err
	}
	if b.FirstReceiver != "" {
		chosen := ChosenAuto
		if b.FirstReceiver == p.Target {
			chosen = ChosenManager
		}
		return step{chosen, b.FirstReceiver}, nil
	}
	if len(cands) == 0 {
		return step{ChosenManager, p.Target}, nil
	}
	loads, err := m.Loads(ctx, cands)
	if err != nil {
		return step{}, fmt.Errorf("handover: candidate loads: %w", err)
	}
	slices.SortFunc(cands, func(a, b string) int {
		la, lb := loads[a], loads[b]
		return cmp.Or(cmp.Compare(la.Open, lb.Open), la.LastAssignedAt.Compare(lb.LastAssignedAt), cmp.Compare(a, b))
	})
	return step{ChosenAuto, cands[0]}, nil
}
