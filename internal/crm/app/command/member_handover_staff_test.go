package command_test

import (
	"testing"

	"github.com/google/uuid"
)

// ADR 0077: a deactivation made by platform staff, who are no member of the company, stamps every
// assignment-history row of the handover with the operator and no member, never with the leaver.
func TestMemberHandover_StaffDeactivationStampsTheOperatorNeverTheLeaver(t *testing.T) {
	t.Parallel()
	w, h, _ := newHandoverWorld(t, onlyThese{memHeir: true, memLeaver: true})
	lead := w.leadOf(t, memLeaver, "")
	operator := uuid.NewString()
	cmd := handoverCmd("manager", memHeir)
	cmd.RequestedBy, cmd.OperatorPersonID = "", operator

	if err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	rows := w.history.ForLead(testTenantID, lead)
	last := rows[len(rows)-1]
	if w.holder(t, lead) != memHeir || !last.ByStaff() || last.ActOperatorID() != operator || last.AssignedByMembershipID() != "" || last.BatchID() != cmd.HandoverID.String() {
		t.Fatalf("history row: staff=%v operator=%q member=%q batch=%q", last.ByStaff(), last.ActOperatorID(), last.AssignedByMembershipID(), last.BatchID())
	}
}

// A plan with neither the deactivating member nor an operator is refused: the leaver is never the stamp.
func TestMemberHandover_WithoutAnActorIsRefused(t *testing.T) {
	t.Parallel()
	w, h, _ := newHandoverWorld(t, onlyThese{memHeir: true, memLeaver: true})
	lead := w.leadOf(t, memLeaver, "")
	cmd := handoverCmd("manager", memHeir)
	cmd.RequestedBy = ""
	if err := h.Handle(t.Context(), cmd); err == nil {
		t.Fatal("a handover with no actor was accepted")
	}
	if w.holder(t, lead) != memLeaver {
		t.Fatal("a refused handover moved a lead")
	}
}
