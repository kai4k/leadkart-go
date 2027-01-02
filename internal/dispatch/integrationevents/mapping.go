package integrationevents

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

// ErrInvalidUUID is the sentinel returned when a domain ID string
// fails to parse as a UUID. Normally IMPOSSIBLE because aggregates
// validate IDs at construction time — surfaces only if validation is
// bypassed (programmer error).
var ErrInvalidUUID = errors.New("dispatch integrationevents: invalid uuid")

// FromDomainEvent translates a recognised Dispatch domain event into
// its canonical integration event. Used by the repository adapter's
// drain helper — domain events emitted by the aggregate flow through
// here BEFORE they hit the dispatch.outbox table.
//
// The two domain events ([consignmentnote.CreatedEvent],
// [consignmentnote.StatusChangedEvent]) fan out into FIVE integration
// events because StatusChanged carries a (PriorStatus, NewStatus)
// pair and each transition deserves its own wire alias for clean
// subscriber routing.
//
// Panics on UNKNOWN domain event type — programmer error, fail-loud
// (mirror of crm integrationevents.FromDomainEvent rationale).
//
//nolint:cyclop // Switch dispatcher — one case per recognised domain event.
func FromDomainEvent(d any) (Event, error) {
	switch e := d.(type) {

	case consignmentnote.CreatedEvent:
		cnID, err := parseUUID("consignment_note_id", e.ConsignmentNoteID.String())
		if err != nil {
			return nil, err
		}
		tID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		oID, err := parseUUID("order_id", e.OrderID.String())
		if err != nil {
			return nil, err
		}
		createdBy, err := parseUUID("created_by_membership_id", e.CreatedByMembershipID.String())
		if err != nil {
			return nil, err
		}
		var eta *time.Time
		if e.ExpectedDeliveryAt != nil {
			t := e.ExpectedDeliveryAt.UTC()
			eta = &t
		}
		return ConsignmentNoteCreatedV1{
			ConsignmentNoteID:     cnID,
			TenantIDClaim:         tID,
			OrderID:               oID,
			CarrierName:           e.CarrierName,
			BoxCount:              e.BoxCount,
			WeightGrams:           e.WeightGrams,
			ExpectedDeliveryAtUTC: eta,
			CreatedByMembershipID: createdBy,
			OccurredAtUTC:         e.CreatedAt.UTC(),
		}, nil

	case consignmentnote.StatusChangedEvent:
		cnID, err := parseUUID("consignment_note_id", e.ConsignmentNoteID.String())
		if err != nil {
			return nil, err
		}
		tID, err := parseUUID("tenant_id", e.TenantID.String())
		if err != nil {
			return nil, err
		}
		oID, err := parseUUID("order_id", e.OrderID.String())
		if err != nil {
			return nil, err
		}
		actor, err := parseUUID("transitioned_by_membership", e.TransitionedByMembership.String())
		if err != nil {
			return nil, err
		}
		// Fan out by NewStatus — each terminal/transition has its own
		// wire alias so subscribers route on the alias they care about
		// rather than parsing the StatusChanged envelope.
		switch e.NewStatus {
		case consignmentnote.StatusDispatched:
			// StatusChangedEvent doesn't carry docket_number (it lives on
			// the aggregate). Surfaced empty here; the repository's
			// drainConsignmentNoteEvents enriches it from
			// cn.DocketNumber() before the outbox write — the event never
			// ships empty.
			return ConsignmentNoteDispatchedV1{
				ConsignmentNoteID:        cnID,
				TenantIDClaim:            tID,
				OrderID:                  oID,
				DocketNumber:             "",
				TransitionedByMembership: actor,
				OccurredAtUTC:            e.TransitionedAt.UTC(),
			}, nil
		case consignmentnote.StatusInTransit:
			return ConsignmentNoteInTransitV1{
				ConsignmentNoteID:        cnID,
				TenantIDClaim:            tID,
				OrderID:                  oID,
				TransitionedByMembership: actor,
				OccurredAtUTC:            e.TransitionedAt.UTC(),
			}, nil
		case consignmentnote.StatusDelivered:
			return ConsignmentDeliveredV1{
				ConsignmentNoteID:        cnID,
				TenantIDClaim:            tID,
				OrderID:                  oID,
				DeliveredAtUTC:           e.TransitionedAt.UTC(),
				TransitionedByMembership: actor,
				OccurredAtUTC:            e.TransitionedAt.UTC(),
			}, nil
		case consignmentnote.StatusFailed:
			return ConsignmentNoteFailedV1{
				ConsignmentNoteID:        cnID,
				TenantIDClaim:            tID,
				OrderID:                  oID,
				Reason:                   "", // enriched from cn.FailureReason() in drainConsignmentNoteEvents before the outbox write
				FailedAtUTC:              e.TransitionedAt.UTC(),
				TransitionedByMembership: actor,
				OccurredAtUTC:            e.TransitionedAt.UTC(),
			}, nil
		default:
			return nil, fmt.Errorf("dispatch integrationevents: unmapped status transition %s", e.NewStatus)
		}

	case consignmentnote.DeliveryCorrectedEvent:
		return deliveryCorrectedFrom(e)

	case consignmentnote.DispatchRequestedEvent:
		return dispatchRequestedFrom(e)

	case consignmentnote.DispatchFailedEvent:
		return dispatchFailedFrom(e)

	default:
		panic(fmt.Sprintf("dispatch integrationevents: unmapped domain event %T", d))
	}
}

// parseUUID parses + returns ErrInvalidUUID on failure.
func parseUUID(name, s string) (uuid.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %s=%q: %w", ErrInvalidUUID, name, s, err)
	}
	return u, nil
}

// deliveryCorrectedFrom maps a delivery taken back.
func deliveryCorrectedFrom(e consignmentnote.DeliveryCorrectedEvent) (Event, error) {
	ids := make([]uuid.UUID, 4)
	for i, f := range []struct{ name, value string }{
		{"consignment_note_id", e.ConsignmentNoteID.String()},
		{"tenant_id", e.TenantID.String()},
		{"order_id", e.OrderID.String()},
		{"corrected_by_membership", e.CorrectedBy.String()},
	} {
		id, err := parseUUID(f.name, f.value)
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	return ConsignmentDeliveryCorrectedV1{
		ConsignmentNoteID: ids[0], TenantIDClaim: ids[1], OrderID: ids[2], CorrectedByMembership: ids[3],
		OccurredAtUTC: e.CorrectedAt.UTC(),
	}, nil
}

// dispatchRequestedFrom maps the start (or re-send) of a dispatch attempt.
func dispatchRequestedFrom(e consignmentnote.DispatchRequestedEvent) (Event, error) {
	ids, err := sagaIDs(e.ConsignmentNoteID.String(), e.TenantID, e.OrderID.String(), e.AttemptID, e.RequestedBy.String())
	if err != nil {
		return nil, err
	}
	return ConsignmentDispatchRequestedV1{
		ConsignmentNoteID: ids.note, OrderID: ids.order, AttemptID: ids.attempt, DocketNumber: e.DocketNumber,
		RequestedByMembership: ids.requestedBy, TenantIDClaim: ids.tenant, OccurredAtUTC: e.RequestedAt.UTC(),
	}, nil
}

// dispatchFailedFrom maps the end of a refused attempt.
func dispatchFailedFrom(e consignmentnote.DispatchFailedEvent) (Event, error) {
	ids, err := sagaIDs(e.ConsignmentNoteID.String(), e.TenantID, e.OrderID.String(), e.AttemptID, e.RequestedBy.String())
	if err != nil {
		return nil, err
	}
	return ConsignmentDispatchFailedV1{
		ConsignmentNoteID: ids.note, OrderID: ids.order, AttemptID: ids.attempt, Reason: e.Code.String(),
		RequestedByMembership: ids.requestedBy, TenantIDClaim: ids.tenant, OccurredAtUTC: e.FailedAt.UTC(),
	}, nil
}

// sagaIdentities are the five ids every saga event of Dispatch carries.
type sagaIdentities struct{ note, tenant, order, attempt, requestedBy uuid.UUID }

func sagaIDs(note string, tenantID tenancy.ID, order, attempt, requestedBy string) (sagaIdentities, error) {
	var out sagaIdentities
	for _, f := range []struct {
		name string
		raw  string
		dst  *uuid.UUID
	}{
		{"consignment_note_id", note, &out.note}, {"tenant_id", tenantID.String(), &out.tenant}, {"order_id", order, &out.order},
		{"attempt_id", attempt, &out.attempt}, {"requested_by_membership", requestedBy, &out.requestedBy},
	} {
		u, err := parseUUID(f.name, f.raw)
		if err != nil {
			return sagaIdentities{}, err
		}
		*f.dst = u
	}
	return out, nil
}
