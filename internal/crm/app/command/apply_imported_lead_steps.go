package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ApplyImportedLeadStepsCommand names the leads of one imported chunk (crm.leads_imported.v1).
type ApplyImportedLeadStepsCommand struct {
	TenantID tenant.ID
	LeadIDs  []uuid.UUID
}

// ApplyImportedLeadStepsHandler turns the next step each imported lead's row named into records: the row's
// notes become the lead's note (filed under the member who imported, kept once per import row), and the next
// follow-up becomes ONE manual reminder for the lead's owner (the importer when nobody owns it yet), which
// carries the projected owner as every reminder does. A lost lead takes no reminder, and a lead nobody can be
// named for (a LeadKart staff import to no owner) keeps its step unwritten. Each write is its own aggregate in
// its own transaction, and replay-safe: the note by its import and key, the reminder by an id derived from
// the lead and its due instant; the lead forgets its step last, so a redelivery after a crash finishes it.
type ApplyImportedLeadStepsHandler struct {
	steps     ImportStepStore
	notes     leadnote.Repository
	reminders CreateReminderHandler
	now       func() time.Time
	newNoteID func() leadnote.ID
}

// NewApplyImportedLeadStepsHandler wires the handler; every dependency is required.
func NewApplyImportedLeadStepsHandler(steps ImportStepStore, notes leadnote.Repository, reminders CreateReminderHandler,
	now func() time.Time, newNoteID func() leadnote.ID,
) ApplyImportedLeadStepsHandler {
	if steps == nil || notes == nil || now == nil || newNoteID == nil {
		panic("command: NewApplyImportedLeadStepsHandler all dependencies required")
	}
	return ApplyImportedLeadStepsHandler{steps: steps, notes: notes, reminders: reminders, now: now, newNoteID: newNoteID}
}

// Handle applies the steps of the chunk's leads; the first failure is returned (the event is redelivered).
func (h ApplyImportedLeadStepsHandler) Handle(ctx context.Context, cmd ApplyImportedLeadStepsCommand) error {
	ids := make([]string, len(cmd.LeadIDs))
	for i, id := range cmd.LeadIDs {
		ids[i] = id.String()
	}
	pending, err := h.steps.PendingSteps(ctx, cmd.TenantID, ids)
	if err != nil {
		return fmt.Errorf("crm apply imported lead steps: %w", err)
	}
	for _, s := range pending {
		if err := h.apply(ctx, cmd.TenantID, s); err != nil {
			return fmt.Errorf("crm apply imported lead steps: lead %s: %w", s.LeadID, err)
		}
	}
	return nil
}

func (h ApplyImportedLeadStepsHandler) apply(ctx context.Context, tid tenant.ID, s PendingStep) error {
	author := s.Importer
	if author == "" {
		author = s.Owner
	}
	if author == "" {
		return nil // no member to file it under: the step stays on the lead
	}
	if s.Note != "" {
		n, err := leadnote.NewImported(h.newNoteID(), tid, crmlead.ID(s.LeadID), s.Note, author, "", s.ImportID.String(), s.SourceKey, h.now())
		if err != nil {
			return err
		}
		if _, err := h.notes.Add(ctx, n); err != nil {
			return err
		}
	}
	if !s.FollowUpAt.IsZero() && s.Stage != string(crmlead.StageLost) {
		assignee := s.Owner
		if assignee == "" {
			assignee = s.Importer
		}
		_, err := h.reminders.Handle(ctx, CreateReminderCommand{TenantID: tid, LeadID: crmlead.ID(s.LeadID), AssignedToMembershipID: assignee,
			CreatedByMembershipID: author, Type: reminder.TypeManual, DueAt: s.FollowUpAt,
			ID: reminder.ID(bulkimport.ImportedFollowUpID(s.LeadID, s.FollowUpAt))})
		if err != nil && !errors.Is(err, ErrLeadTerminal) {
			return err
		}
	}
	return h.steps.ClearStep(ctx, tid, s.LeadID)
}
