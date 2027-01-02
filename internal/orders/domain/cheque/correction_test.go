package cheque_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
)

const why = "entered against the wrong cheque"

func deposited(t *testing.T) *cheque.Cheque {
	t.Helper()
	c := mustNew(t, nil)
	must(t, c.Deposit(day("2026-12-11")))
	c.PullEvents()
	return c
}

func TestUndoDeposit(t *testing.T) {
	t.Parallel()
	c := deposited(t)
	must(t, c.UndoDeposit(why, "m2", day("2026-12-12")))
	if c.State() != cheque.StateInHand || c.DepositedOn() != nil {
		t.Fatalf("state=%s depositedOn=%v", c.State(), c.DepositedOn())
	}
	got := c.Corrections()
	if len(got) != 1 || got[0].Step != cheque.StepDeposit || !got[0].UndoneDate.Equal(day("2026-12-11")) ||
		got[0].Reason != why || got[0].By != "m2" || got[0].Presentation != 1 {
		t.Fatalf("corrections = %+v", got)
	}
	if err := c.UndoDeposit(why, "m2", day("2026-12-12")); !errors.Is(err, cheque.ErrInvalidTransition) {
		t.Fatalf("second undo: %v", err)
	}
}

func TestUndoClearance(t *testing.T) {
	t.Parallel()
	c := deposited(t)
	must(t, c.Clear(day("2026-12-13")))
	if err := c.UndoClearance("short", "m2", day("2026-12-14")); !errors.Is(err, cheque.ErrInvalid) {
		t.Fatalf("short reason: %v", err)
	}
	must(t, c.UndoClearance(why, "m2", day("2026-12-14")))
	if c.State() != cheque.StateDeposited || c.ClearedOn() != nil || c.Presentations() != 1 {
		t.Fatalf("state=%s clearedOn=%v presentations=%d", c.State(), c.ClearedOn(), c.Presentations())
	}
	if got := c.Corrections(); len(got) != 1 || got[0].Step != cheque.StepClearance || !got[0].UndoneDate.Equal(day("2026-12-13")) {
		t.Fatalf("corrections = %+v", got)
	}
	must(t, c.Clear(day("2026-12-14")))
}

func TestUndoSettlement(t *testing.T) {
	t.Parallel()
	c := deposited(t)
	must(t, c.Bounce(cheque.BounceInput{On: day("2026-12-13"), Reason: cheque.ReasonInsufficientFunds, MemoReceivedOn: day("2026-12-13"), By: "m1"}))
	must(t, c.SendNotice(day("2026-12-14"), nil, "m1"))
	must(t, c.Settle(day("2026-12-15"), "m1"))
	c.PullEvents()
	must(t, c.UndoSettlement(why, "m2", day("2026-12-16")))
	last := c.Returns()[0]
	if c.State() != cheque.StateBounced || last.SettledOn != nil {
		t.Fatalf("state=%s settledOn=%v", c.State(), last.SettledOn)
	}
	evs := c.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %#v", evs)
	}
	undone, ok := evs[0].(cheque.SettlementUndoneEvent)
	if !ok || undone.Return.NoticeSentOn == nil || undone.By != "m2" {
		t.Fatalf("event = %#v", evs[0])
	}
}
