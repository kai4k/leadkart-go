package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// AddLeadNoteCommand writes one note on a lead.
type AddLeadNoteCommand struct {
	TenantID              tenant.ID
	LeadID                crmlead.ID
	Body                  string
	CreatedByMembershipID string
	// OnlyAssignedTo, when set, limits the command to a lead assigned to one of these memberships: any
	// other lead does not exist for the caller (ErrLeadNotFound). nil means unrestricted.
	OnlyAssignedTo []string
}

// AddLeadNoteResult names the new note.
type AddLeadNoteResult struct{ NoteID leadnote.ID }

// AddLeadNoteHandler writes a note. The lead is only read, for its scope: a note is its own aggregate and
// takes no lock on the lead, and a lead in any stage accepts one, a lost or a converted lead included.
type AddLeadNoteHandler struct {
	leads     crmlead.Repository
	notes     leadnote.Repository
	now       func() time.Time
	newNoteID func() leadnote.ID
}

// NewAddLeadNoteHandler wires the handler; newNoteID is the id factory (the arch gate keeps ids out of handlers).
func NewAddLeadNoteHandler(leads crmlead.Repository, notes leadnote.Repository, now func() time.Time, newNoteID func() leadnote.ID) AddLeadNoteHandler {
	if leads == nil || notes == nil || now == nil || newNoteID == nil {
		panic("command: NewAddLeadNoteHandler needs leads, notes, now and newNoteID")
	}
	return AddLeadNoteHandler{leads: leads, notes: notes, now: now, newNoteID: newNoteID}
}

// Handle checks the lead is the caller's to see, then adds the note.
func (h AddLeadNoteHandler) Handle(ctx context.Context, cmd AddLeadNoteCommand) (AddLeadNoteResult, error) {
	if cmd.TenantID.IsZero() || cmd.LeadID.IsZero() || cmd.CreatedByMembershipID == "" {
		return AddLeadNoteResult{}, errors.New("crm add_lead_note: tenant, lead and author required")
	}
	lead, err := h.leads.GetByID(ctx, cmd.TenantID, cmd.LeadID)
	switch {
	case errors.Is(err, crmlead.ErrNotFound):
		return AddLeadNoteResult{}, ErrLeadNotFound
	case err != nil:
		return AddLeadNoteResult{}, fmt.Errorf("crm add_lead_note: read lead: %w", err)
	case !leadInScope(lead, cmd.OnlyAssignedTo):
		return AddLeadNoteResult{}, ErrLeadNotFound
	}
	n, err := leadnote.New(h.newNoteID(), cmd.TenantID, cmd.LeadID, cmd.Body, cmd.CreatedByMembershipID, h.now())
	if err != nil {
		return AddLeadNoteResult{}, fmt.Errorf("crm add_lead_note: %w", err)
	}
	if _, err := h.notes.Add(ctx, n); err != nil {
		return AddLeadNoteResult{}, fmt.Errorf("crm add_lead_note: persist: %w", err)
	}
	return AddLeadNoteResult{NoteID: n.ID()}, nil
}
