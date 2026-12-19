package integrationevents

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
)

// ErrUnknown surfaces from FromDomainEvent when the input is not a recognised
// domain event — usually a new aggregate event without a wired integration
// counterpart. Caught in CI by adapter tests and
// TestArch_FromDomainEvent_HandlesAllRegisteredDomainEvents.
var ErrUnknown = errors.New("platform.integrationevents: unrecognised domain event")

// ErrInvalidTenant is a recognised domain event whose tenant id is not a UUID (normally impossible: the
// aggregates validate it at construction).
var ErrInvalidTenant = errors.New("platform.integrationevents: invalid tenant id")

// FromDomainEvent maps a Platform domain event to its integration event. It
// recognises every type enumerated by
// [TestArch_FromDomainEvent_HandlesAllRegisteredDomainEvents] and returns:
//
//  1. (Event, nil) — translated; the outbox writer persists it.
//  2. (nil, nil)   — intentional suppression. The handler emits the integration
//     event directly because the wire shape needs data the domain event lacks
//     (e.g. LeadSnapshot, which lives on the PlatformLead Form VO while the
//     domain VerifiedEvent carries only IDs + timestamps). Suppressing here
//     avoids a duplicate emit.
//  3. (nil, ErrUnknown) — a new domain event with no mapper case; arch test fails.
//
// Adding a domain event: add a case here (the arch test enforces it). Map it
// with return (event, nil), or suppress with return nil, nil plus a WHY comment.
//
//nolint:cyclop // Switch dispatcher — one case per recognised domain event.
func FromDomainEvent(d any) (Event, error) {
	switch e := d.(type) {

	// ----- UnverifiedContact -------------------------------------------

	case unverifiedcontact.CreatedEvent:
		return UnverifiedContactCreatedV1{
			ContactID:             e.ContactID.String(),
			CreatedAt:             e.CreatedAt.UTC(),
			CreatedByMembershipID: e.CreatedByMembershipID.String(),
			MobileE164:            e.MobileE164,
		}, nil

	case unverifiedcontact.CallStartedEvent:
		// No Slice 1 event — the verification-call LoggedEvent carries the
		// same information downstream.
		return nil, nil //nolint:nilnil // intentional suppression — caller skips on nil event

	case unverifiedcontact.VerifiedEvent:
		// LeadVerifiedV1 needs the LeadSnapshot, which lives on PlatformLead,
		// not on this contact event. The handler emits it directly in the
		// verify flow (app/command/verify_unverified_contact.go); suppress to
		// avoid a double-emit.
		return nil, nil //nolint:nilnil // intentional suppression — handler emits directly

	case unverifiedcontact.RejectedEvent:
		// No Slice 1 event — captured in audit via the outbox row itself.
		return nil, nil //nolint:nilnil // intentional suppression — audit-only

	case unverifiedcontact.MarkedBusyEvent:
		// Covered by the verification-call LoggedEvent (outcome=busy carries
		// the callback window).
		return nil, nil //nolint:nilnil // intentional suppression — call-log event covers this

	case unverifiedcontact.EditedEvent:
		return UnverifiedContactEditedV1{
			ContactID:      e.ContactID.String(),
			ByMembershipID: e.By.String(),
			MobileChanged:  e.MobileChanged,
			OccurredAtUTC:  e.At.UTC(),
		}, nil

	case donotcontact.ChangedEvent:
		return ContactDoNotContactSetV1{
			ContactID:      e.ViaContactID.String(),
			MobileE164:     e.Mobile,
			Version:        e.Version,
			On:             e.On,
			Reason:         e.Reason,
			ByMembershipID: e.By.String(),
			OccurredAtUTC:  e.At.UTC(),
		}, nil

	// ----- VerificationCall --------------------------------------------

	case verificationcall.LoggedEvent:
		return VerificationCallLoggedV1{
			CallID:               e.CallID.String(),
			ContactID:            e.ContactID.String(),
			OutcomeCode:          string(e.OutcomeCode),
			LoggedAt:             e.LoggedAt.UTC(),
			LoggedByMembershipID: e.LoggedByMembershipID.String(),
		}, nil

	// ----- PlatformLead ------------------------------------------------

	case platformlead.VerifiedEvent:
		// Emitted by the handler with snapshot — see unverifiedcontact.VerifiedEvent above.
		return nil, nil //nolint:nilnil // intentional suppression — handler emits directly

	case platformlead.PurchaseConfirmedEvent:
		// LeadPurchasedV1 needs the LeadSnapshot and the charge; the settle handler emits it.
		return nil, nil //nolint:nilnil // intentional suppression — handler emits directly

	case platformlead.PurchaseRequestedEvent:
		tid, err := uuid.Parse(e.TenantID.String())
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidTenant, err)
		}
		return LeadPurchaseRequestedV1{
			PurchaseID: e.PurchaseID.String(), TenantIDClaim: tid, PlatformLeadID: e.PlatformLeadID.String(),
			RequestedByMembershipID: e.MembershipID.String(), ListPricePaisa: e.ListPricePaisa, AssignToMembershipID: e.AssignTo.String(),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case platformlead.PurchaseFailedEvent:
		tid, err := uuid.Parse(e.TenantID.String())
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidTenant, err)
		}
		return LeadPurchaseFailedV1{
			PurchaseID: e.PurchaseID.String(), TenantIDClaim: tid, PlatformLeadID: e.PlatformLeadID.String(),
			MembershipID: e.MembershipID.String(), Code: e.Code, OccurredAtUTC: e.At.UTC(),
		}, nil

	case platformlead.ListingChangedEvent:
		return LeadListingChangedV1{PlatformLeadID: e.PlatformLeadID.String(), What: e.What, Reason: e.Reason, OccurredAtUTC: e.At.UTC()}, nil

	// ----- LeadAccount -------------------------------------------------

	case leadaccount.EntitlementSetEvent:
		tid, err := uuid.Parse(e.TenantID.String())
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidTenant, err)
		}
		out := LeadEntitlementSetV1{
			TenantIDClaim: tid, Mode: string(e.Entitlement.Mode), AllowanceTotal: e.Entitlement.AllowanceTotal,
			DailyCap: e.Entitlement.DailyCap, SetByPersonID: e.SetBy, Reason: e.Reason, OccurredAtUTC: e.At.UTC(),
		}
		if e.Entitlement.EndsOn != nil {
			out.EndsOn = e.Entitlement.EndsOn.Format(time.DateOnly)
		}
		return out, nil
	}

	return nil, fmt.Errorf("%w: %T", ErrUnknown, d)
}
