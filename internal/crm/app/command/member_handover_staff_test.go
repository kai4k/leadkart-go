package command_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
)

// ADR 0077: a deactivation made by platform staff, who are no member of the company, stamps every
// assignment-history row of the handover with the operator and no member, never with the leaver.
func TestMemberHandover_StaffDeactivationStampsTheOperatorNeverTheLeaver(t *testing.T) {
	t.Parallel()
	w, h, _ := newHandoverWorld(t, onlyThese{memHeir: true, memLeaver: true})
	lead := w.leadOf(t, memLeaver, "")
	operator := uuid.NewString()
	cmd := handoverCmd("manager", memHeir)
	cmd.Plan.RequestedBy, cmd.Plan.OperatorPersonID = "", operator

	if err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	rows := w.history.ForLead(testTenantID, lead)
	at := slices.IndexFunc(rows, func(e *assignmenthistory.Entry) bool { return e.BatchID() == cmd.Plan.ID })
	if at < 0 {
		t.Fatal("no history row of the hand-over")
	}
	last := rows[at]
	if w.holder(t, lead) != memHeir || !last.ByStaff() || last.ActOperatorID() != operator || last.AssignedByMembershipID() != "" || last.BatchID() != cmd.Plan.ID {
		t.Fatalf("history row: staff=%v operator=%q member=%q batch=%q", last.ByStaff(), last.ActOperatorID(), last.AssignedByMembershipID(), last.BatchID())
	}
}

// LVR-I4: a plan with neither the deactivating member nor an operator moves nothing (the leaver is
// never the stamp) and ends in a terminal fallback result, never an error that retries for ever.
func TestMemberHandover_WithoutAnActorIsATerminalFallback(t *testing.T) {
	t.Parallel()
	w, h, ev := newHandoverWorld(t, onlyThese{memHeir: true, memLeaver: true})
	lead := w.leadOf(t, memLeaver, "")
	cmd := handoverCmd("manager", memHeir)
	cmd.Plan.RequestedBy = ""
	if err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatalf("an actor-less plan must report, not retry: %v", err)
	}
	if w.holder(t, lead) != memLeaver {
		t.Fatal("an actor-less handover moved a lead")
	}
	if r := resultOf(t, ev); r.Chosen != "fallback" || r.Remaining != 1 {
		t.Fatalf("result: %+v", r)
	}
}
