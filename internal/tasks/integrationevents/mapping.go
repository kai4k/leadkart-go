package integrationevents

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// FromDomainEvent translates ANY recognised Tasks domain event into
// its canonical integration event. Used by the repository adapters'
// drain helpers: domain events emitted by aggregates flow through
// this function before they are written to the shared common.outbox relay.
//
// Panics on an UNKNOWN domain event type (default branch) per the
// established CRM canon (reviewer H5) — programmer error, fail-loud
// at the boundary so the bug surfaces in tests + dev rather than as
// a silent drop in the request path.
//
//nolint:cyclop // Switch dispatcher — one case per recognised event.
func FromDomainEvent(d any) (Event, error) {
	switch e := d.(type) {

	case workitem.CreatedEvent:
		workItemID, err := parseUUID("work_item_id", e.WorkItemID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		assignedTo, err := parseUUID("assigned_to_membership_id", e.AssignedToMembershipID)
		if err != nil {
			return nil, err
		}
		assignedBy, err := parseUUID("assigned_by_membership_id", e.AssignedByMembershipID)
		if err != nil {
			return nil, err
		}
		createdBy, err := parseUUID("created_by_membership_id", e.CreatedByMembershipID)
		if err != nil {
			return nil, err
		}
		var batchID uuid.UUID
		if e.BatchID != "" {
			batchID, err = parseUUID("batch_id", e.BatchID)
			if err != nil {
				return nil, err
			}
		}
		return WorkItemCreatedV1{
			WorkItemID:             workItemID,
			TenantIDClaim:          tenantID,
			Type:                   e.Type.String(),
			Priority:               e.Priority.String(),
			Title:                  e.Title,
			AssignedToMembershipID: assignedTo,
			AssignedByMembershipID: assignedBy,
			DueAtUTC:               e.DueAt.UTC(),
			BatchID:                batchID,
			SourceModule:           e.SourceModule,
			SourceEntityType:       e.SourceEntityType,
			SourceEntityID:         e.SourceEntityID,
			CreatedByMembershipID:  createdBy,
			OccurredAtUTC:          e.At.UTC(),
		}, nil

	case workitem.StartedEvent:
		// Started is intentionally NOT a wire-published integration event
		// — no downstream consumer in v0.2. Returning a nil-event +
		// nil-error here would defeat the H5 fail-loud invariant, so we
		// emit a dedicated transitional event-mapper exclusion. The
		// outbox writer in adapters/outbox_writer.go filters Started
		// before calling FromDomainEvent.
		return nil, errInternalNotMapped("StartedEvent")

	case workitem.CompletedEvent:
		workItemID, err := parseUUID("work_item_id", e.WorkItemID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		actor, err := parseUUID("actor_membership_id", e.ActorID)
		if err != nil {
			return nil, err
		}
		var credited, reviewedBy uuid.UUID
		if e.ReviewedByMembershipID != "" {
			if credited, err = parseUUID("credited_membership_id", e.CreditedMembershipID); err != nil {
				return nil, err
			}
			if reviewedBy, err = parseUUID("reviewed_by_membership_id", e.ReviewedByMembershipID); err != nil {
				return nil, err
			}
		}
		return WorkItemCompletedV1{
			WorkItemID:             workItemID,
			TenantIDClaim:          tenantID,
			ActorID:                actor,
			CreditedMembershipID:   credited,
			ReviewedByMembershipID: reviewedBy,
			OccurredAtUTC:          e.At.UTC(),
		}, nil

	case workitem.SubmittedEvent:
		ids, err := parseUUIDs("work_item_id", e.WorkItemID.String(), "tenant_id", e.TenantID.String(),
			"assigned_to_membership_id", e.AssignedToMembershipID, "reviewer_membership_id", e.ReviewerMembershipID)
		if err != nil {
			return nil, err
		}
		return WorkItemSubmittedV1{
			WorkItemID: ids[0], TenantIDClaim: ids[1], AssignedToMembershipID: ids[2], ReviewerMembershipID: ids[3],
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case workitem.ReturnedEvent:
		ids, err := parseUUIDs("work_item_id", e.WorkItemID.String(), "tenant_id", e.TenantID.String(),
			"assigned_to_membership_id", e.AssignedToMembershipID, "reviewed_by_membership_id", e.ReviewedByMembershipID)
		if err != nil {
			return nil, err
		}
		return WorkItemReturnedV1{
			WorkItemID: ids[0], TenantIDClaim: ids[1], AssignedToMembershipID: ids[2], ReviewedByMembershipID: ids[3],
			Comment: e.Comment, OccurredAtUTC: e.At.UTC(),
		}, nil

	case workitem.DueSoonEvent:
		ids, err := parseUUIDs("work_item_id", e.WorkItemID.String(), "tenant_id", e.TenantID.String(),
			"assigned_to_membership_id", e.AssignedToMembershipID)
		if err != nil {
			return nil, err
		}
		return WorkItemDueSoonV1{
			WorkItemID: ids[0], TenantIDClaim: ids[1], AssignedToMembershipID: ids[2],
			DueAtUTC: e.DueAt.UTC(), OccurredAtUTC: e.At.UTC(),
		}, nil

	case workitem.CancelledEvent:
		workItemID, err := parseUUID("work_item_id", e.WorkItemID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		actor, err := parseUUID("actor_membership_id", e.ActorID)
		if err != nil {
			return nil, err
		}
		return WorkItemCancelledV1{
			WorkItemID:    workItemID,
			TenantIDClaim: tenantID,
			ActorID:       actor,
			Reason:        e.Reason,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case workitem.OverdueEvent:
		workItemID, err := parseUUID("work_item_id", e.WorkItemID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		assignedTo, err := parseUUID("assigned_to_membership_id", e.AssignedToMembershipID)
		if err != nil {
			return nil, err
		}
		return WorkItemOverdueV1{
			WorkItemID:             workItemID,
			TenantIDClaim:          tenantID,
			AssignedToMembershipID: assignedTo,
			DueAtUTC:               e.DueAt.UTC(),
			OccurredAtUTC:          e.At.UTC(),
		}, nil

	case workitem.ReassignedEvent:
		workItemID, err := parseUUID("work_item_id", e.WorkItemID.String())
		if err != nil {
			return nil, err
		}
		tenantID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		newAssignee, err := parseUUID("new_assignee_membership_id", e.NewAssigneeMembershipID)
		if err != nil {
			return nil, err
		}
		var reassignedBy, operator uuid.UUID
		if e.ReassignedByMembershipID == "" && e.ActOperatorID != "" { // platform staff made the move
			if operator, err = parseUUID("act_operator_id", e.ActOperatorID); err != nil {
				return nil, err
			}
		} else if reassignedBy, err = parseUUID("reassigned_by_membership_id", e.ReassignedByMembershipID); err != nil {
			return nil, err
		}
		var prev uuid.UUID
		if e.PreviousAssignee != "" {
			prev, err = parseUUID("previous_assignee", e.PreviousAssignee)
			if err != nil {
				return nil, err
			}
		}
		return WorkItemAssignedV1{
			WorkItemID:               workItemID,
			TenantIDClaim:            tenantID,
			PreviousAssignee:         prev,
			NewAssigneeMembershipID:  newAssignee,
			ReassignedByMembershipID: reassignedBy,
			ActOperatorID:            operator,
			Reason:                   e.Reason,
			BatchID:                  e.BatchID,
			OccurredAtUTC:            e.At.UTC(),
		}, nil

	case taskseries.CreatedEvent:
		ids, err := parseUUIDs("series_id", e.SeriesID.String(), "tenant_id", e.TenantID.String(),
			"assigned_to_membership_id", e.AssigneeID, "created_by_membership_id", e.CreatedBy)
		if err != nil {
			return nil, err
		}
		return TaskSeriesCreatedV1{
			SeriesID: ids[0], TenantIDClaim: ids[1], Title: e.Title, AssignedToMembershipID: ids[2],
			CreatedByMembershipID: ids[3], OccurredAtUTC: e.At.UTC(),
		}, nil

	case taskseries.PausedEvent:
		ids, err := parseUUIDs("series_id", e.SeriesID.String(), "tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		var actor uuid.UUID
		if e.By != "" {
			if actor, err = parseUUID("actor_membership_id", e.By); err != nil {
				return nil, err
			}
		}
		return TaskSeriesPausedV1{SeriesID: ids[0], TenantIDClaim: ids[1], ActorMembershipID: actor, OccurredAtUTC: e.At.UTC()}, nil

	case taskseries.ResumedEvent:
		ids, err := parseUUIDs("series_id", e.SeriesID.String(), "tenant_id", e.TenantID.String(), "actor_membership_id", e.By)
		if err != nil {
			return nil, err
		}
		return TaskSeriesResumedV1{SeriesID: ids[0], TenantIDClaim: ids[1], ActorMembershipID: ids[2], OccurredAtUTC: e.At.UTC()}, nil

	case taskseries.OccurredEvent:
		ids, err := parseUUIDs("series_id", e.SeriesID.String(), "tenant_id", e.TenantID.String(),
			"assigned_to_membership_id", e.AssigneeID, "assigned_by_membership_id", e.AssignedBy)
		if err != nil {
			return nil, err
		}
		var reviewer uuid.UUID
		if e.ReviewRequired {
			if reviewer, err = parseUUID("reviewer_membership_id", e.ReviewerID); err != nil {
				return nil, err
			}
		}
		return TaskSeriesOccurredV1{
			SeriesID: ids[0], TenantIDClaim: ids[1], OccurrenceDate: e.OccurrenceDate.Format(time.DateOnly),
			DueAtUTC: e.DueAt.UTC(), Title: e.Title, Description: e.Description, Type: e.Type.String(),
			Priority: e.Priority.String(), AssignedToMembershipID: ids[2], AssignedByMembershipID: ids[3],
			ReviewRequired: e.ReviewRequired, ReviewerMembershipID: reviewer, OccurredAtUTC: e.At.UTC(),
		}, nil

	default:
		panic(fmt.Sprintf("tasks integrationevents: unmapped domain event %T", d))
	}
}

// parseUUID is the error-returning UUID parser used by FromDomainEvent.
func parseUUID(name, s string) (uuid.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %s=%q: %w", ErrInvalidUUID, name, s, err)
	}
	return u, nil
}

// parseUUIDs parses name/value pairs, in order.
func parseUUIDs(pairs ...string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		u, err := parseUUID(pairs[i], pairs[i+1])
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, nil
}

// ErrInvalidUUID is the sentinel returned by [parseUUID] / FromDomainEvent
// when a domain ID string fails to parse.
var ErrInvalidUUID = invalidUUIDErr("tasks integrationevents: invalid uuid")

type invalidUUIDErr string

func (u invalidUUIDErr) Error() string { return string(u) }

// errInternalNotMapped is the sentinel returned from FromDomainEvent
// for domain events that the adapter is expected to FILTER BEFORE
// calling FromDomainEvent (e.g. StartedEvent — no wire-published
// counterpart in v0.2). The adapter checks IsNotMapped(err) and skips
// the event on a true.
func errInternalNotMapped(name string) error {
	return notMappedErr(name)
}

type notMappedErr string

func (n notMappedErr) Error() string {
	return fmt.Sprintf("tasks integrationevents: %s has no wire counterpart", string(n))
}

// IsNotMapped reports whether err is the not-mapped sentinel. Adapter
// drain helpers check this to skip filtered events.
func IsNotMapped(err error) bool {
	var n notMappedErr
	return errors.As(err, &n)
}
