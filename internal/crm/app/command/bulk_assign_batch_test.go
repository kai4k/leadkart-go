package command_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// memNewRep is the replacement hire who takes the book a leaver left (ADR 0077, "assign the whole book").
const memNewRep = "01923400-0000-7000-8000-cccccccc00a4"

// The book a leaver left is one handover id: a bulk call that names it moves every lead of the batch
// to the new rep in one call, whoever holds them now; the leads the rep already holds are not left
// to do, so a repeat finds nothing and a lead of another batch is never touched.
func TestBulkAssign_ByBatch(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	a, b := w.leadOf(t, memLeaver, ""), w.leadOf(t, memLeaver, "converted")
	elsewhere := w.leadOf(t, memActor, "")
	first, err := w.bulk.Handle(t.Context(), command.BulkAssignLeadsCommand{
		TenantID: testTenantID, ToAssignee: memHeir, ActedBy: memActor, Reason: "Left the company", FromAssignee: memLeaver, Scope: scopeAll})
	if err != nil || first.Assigned != 2 {
		t.Fatalf("the handover: %+v, %v", first, err)
	}

	cmd := command.BulkAssignLeadsCommand{TenantID: testTenantID, ToAssignee: memNewRep, ActedBy: memActor, Reason: "Replacement hire", FromBatch: first.BatchID, Scope: scopeAll}
	out, err := w.bulk.Handle(t.Context(), cmd)
	if err != nil || out.Assigned != 2 || out.Remaining != 0 {
		t.Fatalf("the whole book: %+v, %v, want 2 assigned and none remaining", out, err)
	}
	for _, id := range []crmlead.ID{a, b} {
		if w.holder(t, id) != memNewRep {
			t.Errorf("lead %s held by %s, want the new rep", id, w.holder(t, id))
		}
	}
	if w.holder(t, elsewhere) != memActor {
		t.Error("a lead outside the batch moved")
	}
	again, err := w.bulk.Handle(t.Context(), cmd)
	if err != nil || again.Assigned != 0 || again.Remaining != 0 {
		t.Fatalf("a repeat: %+v, %v, want nothing left to do", again, err)
	}
}

// A batch is a third, exclusive way to select leads.
func TestBulkAssign_BatchIsExclusive(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	id := w.leadOf(t, memLeaver, "")
	for name, cmd := range map[string]command.BulkAssignLeadsCommand{
		"with lead ids":        {LeadIDs: []crmlead.ID{id}, FromBatch: "b"},
		"with a source member": {FromAssignee: memLeaver, FromBatch: "b"},
	} {
		cmd.TenantID, cmd.ToAssignee, cmd.ActedBy, cmd.Reason, cmd.Scope = testTenantID, memHeir, memActor, "r", scopeAll
		if _, err := w.bulk.Handle(t.Context(), cmd); !errors.Is(err, command.ErrBulkSelection) {
			t.Errorf("%s: %v, want ErrBulkSelection", name, err)
		}
	}
}
