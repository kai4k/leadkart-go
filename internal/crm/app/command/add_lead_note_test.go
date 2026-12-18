package command_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote/leadnotetest"
)

const noteAuthor = "01923400-0000-7000-8000-cccccccc0004"

func newNoteHandler(leads crmlead.Repository, notes leadnote.Repository) command.AddLeadNoteHandler {
	return command.NewAddLeadNoteHandler(leads, notes, fixedTime, func() leadnote.ID { return leadnote.ID(ids.NewV7().String()) })
}

func TestAddLeadNote_WritesTheNoteOnTheLead(t *testing.T) {
	t.Parallel()
	leads, notes := newFakeLeads(), leadnotetest.NewFakeRepository()
	id := seedLead(t, leads)
	out, err := newNoteHandler(leads, notes).Handle(t.Context(), command.AddLeadNoteCommand{TenantID: testTenantID, LeadID: id, Body: "asked for a quote", CreatedByMembershipID: noteAuthor})
	if err != nil || out.NoteID.IsZero() {
		t.Fatalf("Handle: %v %+v", err, out)
	}
	rows := notes.ForLead(testTenantID, id)
	if len(rows) != 1 || rows[0].Body() != "asked for a quote" || rows[0].CreatedByMembershipID() != noteAuthor || notes.Events != 1 {
		t.Fatalf("notes = %+v, events %d", rows, notes.Events)
	}
}

// A note on a lost or converted lead is allowed: what was said about a lead stays sayable.
func TestAddLeadNote_TerminalLeadsAcceptNotes(t *testing.T) {
	t.Parallel()
	for _, stage := range []crmlead.Stage{crmlead.StageLost, crmlead.StageConverted} {
		leads, notes := newFakeLeads(), leadnotetest.NewFakeRepository()
		id := seedLeadAt(t, leads, stage)
		if _, err := newNoteHandler(leads, notes).Handle(t.Context(), command.AddLeadNoteCommand{TenantID: testTenantID, LeadID: id, Body: "after the fact", CreatedByMembershipID: noteAuthor}); err != nil {
			t.Errorf("%s lead: %v", stage, err)
		}
		if len(notes.ForLead(testTenantID, id)) != 1 {
			t.Errorf("%s lead: the note is not stored", stage)
		}
	}
}

// A lead outside the caller's scope does not exist for the caller, and takes no note.
func TestAddLeadNote_ALeadOutsideTheScopeIsNotFound(t *testing.T) {
	t.Parallel()
	leads, notes := newFakeLeads(), leadnotetest.NewFakeRepository()
	id := seedLead(t, leads)
	h := newNoteHandler(leads, notes)
	for name, scope := range map[string][]string{
		"someone else":  {"01923400-0000-7000-8000-cccccccc00ff"},
		"nobody at all": {},
	} {
		_, err := h.Handle(t.Context(), command.AddLeadNoteCommand{TenantID: testTenantID, LeadID: id, Body: "x", CreatedByMembershipID: noteAuthor, OnlyAssignedTo: scope})
		if !errors.Is(err, command.ErrLeadNotFound) {
			t.Errorf("%s: err = %v, want ErrLeadNotFound", name, err)
		}
	}
	if _, err := h.Handle(t.Context(), command.AddLeadNoteCommand{TenantID: testTenantID, LeadID: "missing", Body: "x", CreatedByMembershipID: noteAuthor}); !errors.Is(err, command.ErrLeadNotFound) {
		t.Errorf("a missing lead: %v", err)
	}
	if len(notes.Notes) != 0 {
		t.Fatalf("a refused note was stored: %d", len(notes.Notes))
	}
}

func TestAddLeadNote_RefusesABadBody(t *testing.T) {
	t.Parallel()
	leads, notes := newFakeLeads(), leadnotetest.NewFakeRepository()
	id := seedLead(t, leads)
	h := newNoteHandler(leads, notes)
	if _, err := h.Handle(t.Context(), command.AddLeadNoteCommand{TenantID: testTenantID, LeadID: id, Body: "   ", CreatedByMembershipID: noteAuthor}); !errors.Is(err, leadnote.ErrInvalid) {
		t.Errorf("a blank body: %v", err)
	}
	_, err := h.Handle(t.Context(), command.AddLeadNoteCommand{TenantID: testTenantID, LeadID: id, Body: strings.Repeat("a", 2001), CreatedByMembershipID: noteAuthor})
	if !errors.Is(err, textlimit.ErrInvalid) {
		t.Errorf("a body over 2000: %v, want the text limit's refusal", err)
	}
	if len(notes.Notes) != 0 {
		t.Fatalf("a refused note was stored")
	}
}
