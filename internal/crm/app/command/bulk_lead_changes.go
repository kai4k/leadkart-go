package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// MaxBulkChangeLeads is the most leads one bulk stage, temperature or reminder call changes: each lead is
// its own transaction, so the bound keeps one call's work (and its replay) small.
const MaxBulkChangeLeads = 200

// Bounds the whole call checks once, as the domain checks them per lead: a lost reason in bytes, a reminder's notes in characters.
const (
	lostReasonBytes    = 1000
	reminderNotesChars = 2000
)

// ErrBulkTooMany is a call that names more than [MaxBulkChangeLeads] distinct leads.
var ErrBulkTooMany = errors.New("crm: too many leads in one bulk change")

// ErrBulkCommandIDRequired is a bulk reminder call without its command id: the id each reminder is derived from.
var ErrBulkCommandIDRequired = errors.New("crm: a bulk reminder call requires its command id")

// Skip codes of a bulk change, beside [SkipCodeLeadNotFound].
const (
	// SkipCodeLeadTerminal marks a lead that is lost or converted where the change needs a live one.
	SkipCodeLeadTerminal = "lead_terminal"
	// SkipCodeStageNotAllowed marks a lead the state machine cannot move to the stage (a backtrack or a skip).
	SkipCodeStageNotAllowed = "stage_not_allowed"
	// SkipCodeUnchanged marks a lead already at the stage or temperature asked for: nothing was written.
	SkipCodeUnchanged = "unchanged"
)

// BulkChangeResult is the answer of one bulk change: the call's batch id, how many leads changed and the leads
// it skipped with why. A skipped lead is named, never silent; the rest of the call stands.
type BulkChangeResult struct {
	BatchID string
	Changed int
	Skipped []BulkSkip
}

// BulkLeadsSelection is who a bulk change is for: the listed leads, inside the caller's scope.
type BulkLeadsSelection struct {
	TenantID tenancy.ID
	LeadIDs  []crmlead.ID
	// ChangedBy is the member making the change (every lead's event and history carry it).
	ChangedBy string
	// OnlyAssignedTo is the caller's lead scope (nil = the company); a lead outside it is skipped as
	// [SkipCodeLeadNotFound], indistinguishable from one that does not exist (ADR 0076 V10).
	OnlyAssignedTo []string
}

// BulkChangeStageCommand moves leads to a stage; stage lost needs LostReason (words only, coded as other).
type BulkChangeStageCommand struct {
	BulkLeadsSelection
	Stage      crmlead.Stage
	LostReason string
}

// BulkChangeTemperatureCommand sets the temperature of leads.
type BulkChangeTemperatureCommand struct {
	BulkLeadsSelection
	Temperature crmlead.Temperature
}

// BulkAddReminderCommand adds one manual reminder, due at DueAt, to each lead: for the lead's owner, else for
// the caller. A lost lead takes none.
type BulkAddReminderCommand struct {
	BulkLeadsSelection
	DueAt time.Time
	Notes string
	// CommandID is the call's X-Command-Id (a UUID): each reminder's id is derived from it and the lead, so the call
	// retried after a failure, or sent twice at once, adds nothing twice.
	CommandID string
}

// The three bulk changes: every lead goes through the same single-lead handler a one-lead call uses, in its own
// transaction (so its event, which names who changed it and when, is that lead's own audit trail), in lead-id
// order; a lead that cannot change is skipped and named.

// BulkChangeStageHandler moves leads to a stage.
type BulkChangeStageHandler struct {
	batches func() string
	stage   ChangeLeadStageHandler
	lose    LoseLeadHandler
	convert ConvertLeadHandler
}

// NewBulkChangeStageHandler wires the handler; every dependency is required.
func NewBulkChangeStageHandler(stage ChangeLeadStageHandler, lose LoseLeadHandler, convert ConvertLeadHandler, newBatchID func() string) BulkChangeStageHandler {
	if newBatchID == nil {
		panic("command: NewBulkChangeStageHandler newBatchID required")
	}
	return BulkChangeStageHandler{batches: newBatchID, stage: stage, lose: lose, convert: convert}
}

// Handle moves each lead to cmd.Stage: a forward step through the state machine, converted through convert,
// lost through lose with the reason.
func (h BulkChangeStageHandler) Handle(ctx context.Context, cmd BulkChangeStageCommand) (BulkChangeResult, error) {
	if !cmd.Stage.IsValid() {
		return BulkChangeResult{}, fmt.Errorf("%w: stage %q", crmlead.ErrInvalid, cmd.Stage)
	}
	if cmd.Stage == crmlead.StageLost {
		if strings.TrimSpace(cmd.LostReason) == "" {
			return BulkChangeResult{}, fmt.Errorf("%w: lost reason required", crmlead.ErrInvalid)
		}
		if err := textlimit.Bytes("lost_reason", cmd.LostReason, lostReasonBytes); err != nil {
			return BulkChangeResult{}, err // the whole call, not one lead: every lead would refuse it
		}
	}
	return bulkEach(ctx, h.batches, cmd.BulkLeadsSelection, func(ctx context.Context, id crmlead.ID, batch string) (bool, error) {
		switch cmd.Stage {
		case crmlead.StageLost:
			return true, h.lose.Handle(ctx, LoseLeadCommand{TenantID: cmd.TenantID, LeadID: id, LostByMembershipID: cmd.ChangedBy, ReasonCode: crmlead.LostOther, Reason: cmd.LostReason, OnlyAssignedTo: cmd.OnlyAssignedTo, BatchID: batch})
		case crmlead.StageConverted:
			return true, h.convert.Handle(ctx, ConvertLeadCommand{TenantID: cmd.TenantID, LeadID: id, ConvertedByMembershipID: cmd.ChangedBy, OnlyAssignedTo: cmd.OnlyAssignedTo, BatchID: batch})
		default:
			return h.stage.Change(ctx, ChangeLeadStageCommand{TenantID: cmd.TenantID, LeadID: id, NewStage: cmd.Stage, ChangedByMembershipID: cmd.ChangedBy, OnlyAssignedTo: cmd.OnlyAssignedTo, BatchID: batch})
		}
	})
}

// BulkChangeTemperatureHandler sets the temperature of leads.
type BulkChangeTemperatureHandler struct {
	batches func() string
	temp    ChangeLeadTemperatureHandler
}

// NewBulkChangeTemperatureHandler wires the handler; every dependency is required.
func NewBulkChangeTemperatureHandler(temp ChangeLeadTemperatureHandler, newBatchID func() string) BulkChangeTemperatureHandler {
	if newBatchID == nil {
		panic("command: NewBulkChangeTemperatureHandler newBatchID required")
	}
	return BulkChangeTemperatureHandler{batches: newBatchID, temp: temp}
}

// Handle sets cmd.Temperature on each lead.
func (h BulkChangeTemperatureHandler) Handle(ctx context.Context, cmd BulkChangeTemperatureCommand) (BulkChangeResult, error) {
	if !cmd.Temperature.IsValid() {
		return BulkChangeResult{}, fmt.Errorf("%w: temperature %q", crmlead.ErrInvalid, cmd.Temperature)
	}
	return bulkEach(ctx, h.batches, cmd.BulkLeadsSelection, func(ctx context.Context, id crmlead.ID, batch string) (bool, error) {
		return h.temp.Change(ctx, ChangeLeadTemperatureCommand{TenantID: cmd.TenantID, LeadID: id, NewTemperature: cmd.Temperature, ChangedByMembershipID: cmd.ChangedBy, OnlyAssignedTo: cmd.OnlyAssignedTo, BatchID: batch})
	})
}

// BulkAddReminderHandler adds one manual reminder to each of leads.
type BulkAddReminderHandler struct {
	reminders CreateReminderHandler
}

// NewBulkAddReminderHandler wires the handler. It takes no lead repository: whose reminder it is (the lead's owner,
// else the caller) is read by [CreateReminderHandler] under the lead's row lock.
func NewBulkAddReminderHandler(reminders CreateReminderHandler) BulkAddReminderHandler {
	return BulkAddReminderHandler{reminders: reminders}
}

// Handle gives each lead one manual reminder at cmd.DueAt, for its owner (the caller when it has none).
func (h BulkAddReminderHandler) Handle(ctx context.Context, cmd BulkAddReminderCommand) (BulkChangeResult, error) {
	if strings.TrimSpace(cmd.CommandID) == "" {
		return BulkChangeResult{}, ErrBulkCommandIDRequired
	}
	if cmd.DueAt.IsZero() {
		return BulkChangeResult{}, fmt.Errorf("%w: due_at required", reminder.ErrInvalid)
	}
	if err := textlimit.Chars("notes", cmd.Notes, reminderNotesChars); err != nil {
		return BulkChangeResult{}, err
	}
	// The call's command id is its batch id too: a retry's reminders group with the first attempt's.
	return bulkEach(ctx, func() string { return cmd.CommandID }, cmd.BulkLeadsSelection, func(ctx context.Context, id crmlead.ID, batch string) (bool, error) {
		_, err := h.reminders.Handle(ctx, CreateReminderCommand{TenantID: cmd.TenantID, LeadID: id,
			ID:                     reminder.ID(idempotency.DerivedID("bulk-reminder", id.String(), cmd.CommandID)),
			AssignedToMembershipID: cmd.ChangedBy, PreferLeadOwner: true, BatchID: batch, CreatedByMembershipID: cmd.ChangedBy,
			Type: reminder.TypeManual, DueAt: cmd.DueAt, Notes: cmd.Notes, OnlyAssignedTo: cmd.OnlyAssignedTo})
		return true, err // a reminder this call already made (a retry) is as made as a new one
	})
}

// bulkEach runs one change per distinct lead, in id order (two overlapping calls queue instead of deadlocking), and
// sorts what it answers into changed and skipped.
func bulkEach(ctx context.Context, newBatchID func() string, sel BulkLeadsSelection, one func(context.Context, crmlead.ID, string) (bool, error)) (BulkChangeResult, error) {
	if sel.TenantID.IsZero() || sel.ChangedBy == "" {
		return BulkChangeResult{}, errors.New("crm bulk change: tenant and actor required")
	}
	ids := slices.Clone(sel.LeadIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		return BulkChangeResult{}, errors.New("crm bulk change: lead ids required")
	}
	if len(ids) > MaxBulkChangeLeads {
		return BulkChangeResult{}, ErrBulkTooMany
	}
	out := BulkChangeResult{BatchID: newBatchID(), Skipped: []BulkSkip{}}
	for _, id := range ids {
		changed, err := one(ctx, id, out.BatchID)
		switch {
		case err == nil && changed:
			out.Changed++
		case err == nil:
			out.Skipped = append(out.Skipped, BulkSkip{ID: id, Code: SkipCodeUnchanged})
		case errors.Is(err, ErrLeadNotFound), errors.Is(err, crmlead.ErrNotFound):
			out.Skipped = append(out.Skipped, BulkSkip{ID: id, Code: SkipCodeLeadNotFound})
		case errors.Is(err, ErrLeadTerminal), errors.Is(err, crmlead.ErrTerminal):
			out.Skipped = append(out.Skipped, BulkSkip{ID: id, Code: SkipCodeLeadTerminal})
		case errors.Is(err, crmlead.ErrInvalid):
			out.Skipped = append(out.Skipped, BulkSkip{ID: id, Code: SkipCodeStageNotAllowed})
		default:
			return BulkChangeResult{}, fmt.Errorf("crm bulk change: lead %s: %w", id, err)
		}
	}
	return out, nil
}
