package integrationevents

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"

	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadlicence"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// FromDomainEvent translates ANY recognised CRM domain event into its
// canonical integration event. Used by the repository adapters' drain
// helpers: domain events emitted by aggregates flow through this
// function before they hit the crm.outbox table.
//
// Panics on an UNKNOWN domain event type (default branch). Per
// reviewer H5: a domain event was minted by some aggregate without a
// matching integration counterpart here — programmer error, fail-loud
// at the boundary so the bug surfaces in tests + dev rather than as
// a silent drop in the request path. CI panic recovery in tests; in
// production the panic bubbles to the outbox writer which fails the
// request — Watermill retry + alert beats silent message loss.
//
// All UUID parsing is via [parseUUID] which returns an error rather
// than panicking (per reviewer H6) — the actual prevention happens at
// AGGREGATE CONSTRUCTION time (crmlead.New / NewFromPurchaseSnapshot /
// calllog.New validate every ID via uuid.Parse). The parseUUID error
// path here is the defense-in-depth in case validation is bypassed.
//
// event. Cyclomatic complexity scales with catalogue size by definition;
// refactoring into a registry map costs more than it pays.
//
//nolint:cyclop // Switch dispatcher — one case per recognised domain
func FromDomainEvent(d any) (Event, error) {
	switch e := d.(type) {

	// ----- crmlead aggregate -----------------------------------------

	case crmlead.Registered:
		return leadsRegistered(e)

	case crmlead.MergedEvent:
		winner, err := parseUUID("winner_id", e.WinnerID.String())
		if err != nil {
			return nil, err
		}
		loser, err := parseUUID("loser_id", e.LoserID.String())
		if err != nil {
			return nil, err
		}
		tid, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		by, err := parseUUID("by", e.MergedByMembershipID)
		if err != nil {
			return nil, err
		}
		return CrmLeadsMergedV1{WinnerID: winner, LoserID: loser, TenantIDClaim: tid, MergedByMembershipID: by, OccurredAtUTC: e.At}, nil

	case crmlead.ConversionUndoRequestedEvent:
		lead, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tid, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		by, err := parseUUID("by", e.RequestedByMembershipID)
		if err != nil {
			return nil, err
		}
		return CrmLeadConversionUndoRequestedV1{LeadID: lead, TenantIDClaim: tid, RequestedByMembershipID: by, OccurredAtUTC: e.At}, nil

	case crmlead.ConversionUndoneEvent:
		lead, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tid, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		by, err := parseUUID("by", e.UndoneByMembershipID)
		if err != nil {
			return nil, err
		}
		return CrmLeadConversionUndoneV1{LeadID: lead, TenantIDClaim: tid, ToStage: string(e.ToStage), UndoneByMembershipID: by, OccurredAtUTC: e.At}, nil

	case leadlicence.ChangedEvent:
		lead, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tid, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		return CrmLeadLicencesChangedV1{LeadID: lead, TenantIDClaim: tid, Licences: leadLicences(e.Licences), OccurredAtUTC: e.At}, nil

	case crmlead.CustomerPhoneSetEvent:
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		return CustomerPhonesSetV1{TenantIDClaim: tenantID, Items: []CustomerPhone{{LeadID: leadID, PhoneE164: e.PhoneE164}}, OccurredAtUTC: e.At.UTC()}, nil

	case crmlead.PurchaseAttachedEvent:
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		purchaseID, err := parseUUID("purchase_id", e.PurchaseID)
		if err != nil {
			return nil, err
		}
		platformLeadID, err := parseUUID("platform_lead_id", e.PlatformLeadID)
		if err != nil {
			return nil, err
		}
		return CrmPurchaseAttachedV1{TenantIDClaim: tenantID, PurchaseID: purchaseID, PlatformLeadID: platformLeadID, LeadID: leadID, OccurredAtUTC: e.At.UTC()}, nil

	case crmlead.AssignedEvent:
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		assignee, err := parseUUID("assignee_membership_id", e.AssigneeMembershipID)
		if err != nil {
			return nil, err
		}
		assignedBy, operator, err := parseActor("assigned_by_membership_id", e.AssignedByMembershipID, e.ActOperatorID)
		if err != nil {
			return nil, err
		}
		var prev uuid.UUID
		if e.PreviousAssignee != "" {
			prev, err = parseUUID("previous_assignee", e.PreviousAssignee)
			if err != nil {
				return nil, err
			}
		}
		var batch uuid.UUID
		if e.BatchID != "" {
			if batch, err = parseUUID("batch_id", e.BatchID); err != nil {
				return nil, err
			}
		}
		return CrmLeadAssignedV1{
			LeadID:                 leadID,
			TenantIDClaim:          tenantID,
			PreviousAssignee:       prev,
			AssigneeMembershipID:   assignee,
			AssignedByMembershipID: assignedBy,
			ActOperatorID:          operator,
			Reason:                 e.Reason,
			AssignmentVersion:      e.Version,
			BatchID:                batch,
			Handover:               e.Handover,
			OccurredAtUTC:          e.At.UTC(),
		}, nil

	case crmlead.StageChangedEvent:
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		changedBy, err := parseUUID("changed_by_membership_id", e.ChangedByMembershipID)
		if err != nil {
			return nil, err
		}
		batch, err := parseOptionalUUID("batch_id", e.BatchID)
		if err != nil {
			return nil, err
		}
		return CrmLeadStageChangedV1{
			LeadID:                leadID,
			TenantIDClaim:         tenantID,
			OldStage:              e.OldStage.String(),
			NewStage:              e.NewStage.String(),
			ChangedByMembershipID: changedBy,
			Reason:                e.Reason,
			BatchID:               batch,
			OccurredAtUTC:         e.At.UTC(),
		}, nil

	case crmlead.TemperatureChangedEvent:
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		changedBy, err := parseUUID("changed_by_membership_id", e.ChangedByMembershipID)
		if err != nil {
			return nil, err
		}
		batch, err := parseOptionalUUID("batch_id", e.BatchID)
		if err != nil {
			return nil, err
		}
		return CrmLeadTemperatureChangedV1{
			LeadID:                leadID,
			TenantIDClaim:         tenantID,
			OldTemperature:        e.OldTemperature.String(),
			NewTemperature:        e.NewTemperature.String(),
			ChangedByMembershipID: changedBy,
			BatchID:               batch,
			OccurredAtUTC:         e.At.UTC(),
		}, nil

	case crmlead.ConvertedEvent:
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		convertedBy, err := parseUUID("converted_by_membership_id", e.ConvertedByMembershipID)
		if err != nil {
			return nil, err
		}
		batch, err := parseOptionalUUID("batch_id", e.BatchID)
		if err != nil {
			return nil, err
		}
		return CrmLeadConvertedV1{
			LeadID:                  leadID,
			TenantIDClaim:           tenantID,
			ConvertedByMembershipID: convertedBy,
			BatchID:                 batch,
			OccurredAtUTC:           e.At.UTC(),
		}, nil

	case crmlead.ReopenedEvent:
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		by, err := parseUUID("reopened_by_membership_id", e.ReopenedByMembershipID)
		if err != nil {
			return nil, err
		}
		return CrmLeadReopenedV1{
			LeadID:        leadID,
			TenantIDClaim: tenantID,
			FromStage:     crmlead.StageLost.String(),
			ToStage:       crmlead.StageContacted.String(),
			By:            by,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case crmlead.LostEvent:
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		lostBy, err := parseUUID("lost_by_membership_id", e.LostByMembershipID)
		if err != nil {
			return nil, err
		}
		batch, err := parseOptionalUUID("batch_id", e.BatchID)
		if err != nil {
			return nil, err
		}
		return CrmLeadLostV1{
			LeadID:             leadID,
			TenantIDClaim:      tenantID,
			LostByMembershipID: lostBy,
			Reason:             e.Reason,
			LostReasonCode:     e.ReasonCode.String(),
			BatchID:            batch,
			OccurredAtUTC:      e.At.UTC(),
		}, nil

	// ----- calllog aggregate -----------------------------------------

	case calllog.LoggedEvent:
		callID, err := parseUUID("call_id", e.CallID.String())
		if err != nil {
			return nil, err
		}
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		loggedBy, err := parseUUID("logged_by_membership_id", e.LoggedByMembershipID)
		if err != nil {
			return nil, err
		}
		out := CrmCallLoggedV1{
			CallID:               callID,
			LeadID:               leadID,
			TenantIDClaim:        tenantID,
			Outcome:              e.Outcome.String(),
			Connected:            e.Outcome.Connected(),
			LoggedByMembershipID: loggedBy,
			OccurredAtUTC:        e.At.UTC(),
		}
		// Per BRD §4.5: the CallbackWindow fields ride the V1 event as
		// additive omitzero values when the caller stamped a callback
		// window on the log_call request.
		if !e.CallbackWindowStart.IsZero() {
			out.CallbackWindowStartAt = e.CallbackWindowStart.UTC()
		}
		if !e.CallbackWindowEnd.IsZero() {
			out.CallbackWindowEndAt = e.CallbackWindowEnd.UTC()
		}
		return out, nil

	// ----- leadnote aggregate ----------------------------------------

	case leadnote.AddedEvent:
		noteID, err := parseUUID("note_id", e.NoteID.String())
		if err != nil {
			return nil, err
		}
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		by, err := parseUUID("by", e.By)
		if err != nil {
			return nil, err
		}
		return CrmLeadNoteAddedV1{NoteID: noteID, LeadID: leadID, TenantIDClaim: tenantID, By: by, OccurredAtUTC: e.At.UTC()}, nil

	// ----- reminder aggregate ----------------------------------------

	case reminder.CreatedEvent:
		reminderID, err := parseUUID("reminder_id", e.ReminderID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		assignedTo, err := parseUUID("assigned_to_membership_id", e.AssignedToMembershipID)
		if err != nil {
			return nil, err
		}
		var sourceCall uuid.UUID
		if e.SourceCallLogID != "" {
			sourceCall, err = parseUUID("source_call_log_id", e.SourceCallLogID)
			if err != nil {
				return nil, err
			}
		}
		var createdBy uuid.UUID
		if e.CreatedByMembershipID != "" {
			createdBy, err = parseUUID("created_by_membership_id", e.CreatedByMembershipID)
			if err != nil {
				return nil, err
			}
		}
		batch, err := parseOptionalUUID("batch_id", e.BatchID)
		if err != nil {
			return nil, err
		}
		return CrmReminderCreatedV1{
			ReminderID:             reminderID,
			TenantIDClaim:          tenantID,
			LeadID:                 leadID,
			AssignedToMembershipID: assignedTo,
			Type:                   e.Type.String(),
			DueAtUTC:               e.DueAt.UTC(),
			SourceCallLogID:        sourceCall,
			CreatedByMembershipID:  createdBy,
			BatchID:                batch,
			OccurredAtUTC:          e.At.UTC(),
		}, nil

	case reminder.MarkedSentEvent:
		reminderID, err := parseUUID("reminder_id", e.ReminderID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		markedBy, err := parseUUID("marked_by_membership_id", e.MarkedByMembershipID)
		if err != nil {
			return nil, err
		}
		return CrmReminderMarkedSentV1{
			ReminderID:           reminderID,
			TenantIDClaim:        tenantID,
			LeadID:               leadID,
			MarkedByMembershipID: markedBy,
			OccurredAtUTC:        e.At.UTC(),
		}, nil

	case reminder.CancelledEvent:
		reminderID, err := parseUUID("reminder_id", e.ReminderID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		cancelledBy, err := parseUUID("cancelled_by_membership_id", e.CancelledByMembershipID)
		if err != nil {
			return nil, err
		}
		return CrmReminderCancelledV1{
			ReminderID:              reminderID,
			TenantIDClaim:           tenantID,
			LeadID:                  leadID,
			CancelledByMembershipID: cancelledBy,
			Reason:                  e.Reason,
			OccurredAtUTC:           e.At.UTC(),
		}, nil

	case reminder.ReassignedEvent:
		var fromLead uuid.UUID
		if e.FromLeadID != "" {
			u, err := parseUUID("from_lead_id", e.FromLeadID.String())
			if err != nil {
				return nil, err
			}
			fromLead = u
		}
		reminderID, err := parseUUID("reminder_id", e.ReminderID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		previous, err := parseUUID("previous_assignee", e.PreviousAssignee)
		if err != nil {
			return nil, err
		}
		next, err := parseUUID("new_assignee_membership_id", e.NewAssignee)
		if err != nil {
			return nil, err
		}
		by, operator, err := parseActor("reassigned_by_membership_id", e.ReassignedByMembershipID, e.ActOperatorID)
		if err != nil {
			return nil, err
		}
		return CrmReminderReassignedV1{
			FromLeadID: fromLead,
			ReminderID: reminderID, TenantIDClaim: tenantID, LeadID: leadID,
			PreviousAssignee: previous, NewAssigneeMembershipID: next, ReassignedByMembershipID: by, ActOperatorID: operator,
			Reason: e.Reason, BatchID: e.BatchID, OccurredAtUTC: e.At.UTC(),
		}, nil

	case reminder.RescheduledEvent:
		reminderID, err := parseUUID("reminder_id", e.ReminderID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		by, err := parseOptionalUUID("by", e.By)
		if err != nil {
			return nil, err
		}
		return CrmReminderRescheduledV1{
			ReminderID: reminderID, TenantIDClaim: tenantID, LeadID: leadID,
			FromDueAt: e.FromDueAt.UTC(), ToDueAt: e.ToDueAt.UTC(), By: by, OccurredAtUTC: e.At.UTC(),
		}, nil

	case reminder.DueEvent:
		reminderID, err := parseUUID("reminder_id", e.ReminderID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		leadID, err := parseUUID("lead_id", e.LeadID.String())
		if err != nil {
			return nil, err
		}
		assignedTo, err := parseUUID("assigned_to", e.AssignedTo)
		if err != nil {
			return nil, err
		}
		var responsible uuid.UUID
		if e.Responsible != "" {
			if responsible, err = parseUUID("responsible", e.Responsible); err != nil {
				return nil, err
			}
		}
		return CrmReminderDueV1{
			ReminderID: reminderID, TenantIDClaim: tenantID, LeadID: leadID, AssignedTo: assignedTo, Responsible: responsible,
			Type: e.Type.String(), DueAt: e.DueAt.UTC(), OccurredAtUTC: e.At.UTC(),
		}, nil

	default:
		// Programmer error per reviewer H5 — a domain event has no
		// integration counterpart wired. Fail-loud: tests recover the
		// panic + report; production aborts the outbox write and the
		// retry/alert path takes over.
		panic(fmt.Sprintf("crm integrationevents: unmapped domain event %T", d))
	}
}

// parseActor parses who made a move: the member of the company, or, when platform staff made it and
// no member did, the operator's person (exactly one is set; both empty is malformed).
func parseActor(name, member, operator string) (by, op uuid.UUID, err error) {
	if member == "" && operator != "" {
		op, err = parseUUID("act_operator_id", operator)
		return uuid.Nil, op, err
	}
	by, err = parseUUID(name, member)
	return by, uuid.Nil, err
}

// parseUUID is the error-returning UUID parser used by FromDomainEvent.
// `name` is the field label embedded in the error message. Per
// reviewer H6: never panic from the request path on a parse failure —
// surface as ErrInvalidUUID so the outbox writer can map it back into
// a 5xx with a clear log line.
// parseOptionalUUID is [parseUUID] for a value that may be absent (zero UUID).
func parseOptionalUUID(name, s string) (uuid.UUID, error) {
	if s == "" {
		return uuid.Nil, nil
	}
	return parseUUID(name, s)
}

func parseUUID(name, s string) (uuid.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %s=%q: %w", ErrInvalidUUID, name, s, err)
	}
	return u, nil
}

// ErrInvalidUUID is the sentinel returned by [parseUUID] / FromDomainEvent
// when a domain ID string fails to parse as a RFC 9562 UUID. Normally
// IMPOSSIBLE because aggregates validate at construction time
// (crmlead.New / NewFromPurchaseSnapshot / calllog.New all call
// validateUUIDString) — surfaces if validation is bypassed.
var ErrInvalidUUID = invalidUUIDErr("crm integrationevents: invalid uuid")

type invalidUUIDErr string

func (u invalidUUIDErr) Error() string { return string(u) }

// leadsRegistered is a lead's Registered as a batch of one.
func leadsRegistered(e crmlead.Registered) (Event, error) {
	leadID, err := parseUUID("lead_id", e.LeadID.String())
	if err != nil {
		return nil, err
	}
	tenantID, err := parseUUID("tenant_id", e.TenantID.String())
	if err != nil {
		return nil, err
	}
	item := RegisteredLead{LeadID: leadID, Stage: e.Stage.String()}
	if e.Assignee != "" {
		if item.Assignee, err = parseUUID("assignee", e.Assignee); err != nil {
			return nil, err
		}
	}
	if e.PurchaseID != "" {
		if item.PurchaseID, err = parseUUID("purchase_id", e.PurchaseID); err != nil {
			return nil, err
		}
	}
	out := LeadsRegisteredV1{TenantIDClaim: tenantID, Source: string(e.Source), OccurredAtUTC: e.At.UTC(), Items: []RegisteredLead{item}}
	if e.Origin != nil {
		out.ImportID = e.Origin.ImportID
	}
	return out, nil
}

// FromDomainEvents maps the events of one write and batches what the design batches (design 2026-12-12
// §4.8, [bulkimport.BatchEvents]): the Registered events of leads that share a company, a source and an
// import become one [LeadsRegisteredV1], placed where the first of them stood. Every other fact stays its
// own event, in order.
func FromDomainEvents(ds []any) ([]Event, error) {
	evs := make([]Event, 0, len(ds))
	for _, d := range ds {
		ev, err := FromDomainEvent(d)
		if err != nil {
			return nil, err
		}
		evs = append(evs, ev)
	}
	return bulkimport.BatchEvents(evs, batchKeyOf, mergeBatch), nil
}

// batchKeyOf is the batch an event belongs to; false for an event that stands alone.
func batchKeyOf(e Event) (batchKey, bool) {
	b, ok := e.(batchable)
	if !ok {
		return batchKey{}, false
	}
	return b.batchKey(), true
}

// mergeBatch folds a later event of a batch into the first.
func mergeBatch(first, later Event) Event {
	f, okFirst := first.(batchable)
	l, okLater := later.(batchable)
	if !okFirst || !okLater { // only batchable events reach here (batchKeyOf admitted them)
		return first
	}
	return f.merge(l)
}

func leadLicences(in []leadlicence.Licence) []LeadLicence {
	day := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.Format(time.DateOnly)
	}
	out := make([]LeadLicence, len(in))
	for i, l := range in {
		out[i] = LeadLicence{Number: l.Number, Forms: l.Forms, ValidFrom: day(l.ValidFrom), ValidTo: day(l.ValidTo), Active: l.Active}
	}
	return out
}
