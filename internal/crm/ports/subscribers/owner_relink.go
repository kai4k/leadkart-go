package subscribers

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// The handler names are CI-stable. DO NOT rename.
const (
	// HandlerOwnerRelinkMembers consumes identity.members_registered.v1 (a create user or a team import).
	HandlerOwnerRelinkMembers = "crm.subscribers.OwnerRelinkMembers"
	// HandlerOwnerRelinkProfile consumes identity.membership_profile_updated.v1 (a member given a mobile by an
	// admin).
	HandlerOwnerRelinkProfile = "crm.subscribers.OwnerRelinkProfile"
	// HandlerOwnerRelinkReactivated consumes identity.membership_reactivated.v1 (a leaver who returns).
	HandlerOwnerRelinkReactivated = "crm.subscribers.OwnerRelinkReactivated"
	// HandlerOwnerRelinkCustomers consumes crm.customers_imported.v1 (CRM's own import chunks).
	HandlerOwnerRelinkCustomers = "crm.subscribers.OwnerRelinkCustomers"
	// HandlerOwnerRelinkLeads is the CI-stable handler name of the relink on crm.leads_imported.v1. DO NOT rename.
	HandlerOwnerRelinkLeads = "crm.subscribers.OwnerRelinkLeads"
	// HandlerOwnerRelinkEmailChanged consumes identity.person_email_changed.v1 (a sign-in email changed by
	// another: an admin, an approver, LeadKart staff).
	HandlerOwnerRelinkEmailChanged = "crm.subscribers.OwnerRelinkEmailChanged"
)

// ownerClaimer is the handler that gives waiting customers to the member holding their owner key.
type ownerClaimer interface {
	Handle(ctx context.Context, cmd command.ClaimOwnersCommand) (command.ClaimOwnersResult, error)
	ClaimWaiting(ctx context.Context, cmd command.ClaimWaitingCommand) (command.ClaimOwnersResult, error)
	ClaimForPerson(ctx context.Context, cmd command.ClaimForPersonCommand) (command.ClaimOwnersResult, error)
}

// OwnerRelinkSubscriber gives an imported customer to its owner when the member its "Owner mobile" or
// "Owner email" names arrives (lane OW). A customer whose owner nobody in the company held at import lands
// unowned, waiting on that key. Two kinds of event close the wait, whichever commits second, so neither
// order leaves a customer waiting for ever:
//   - Identity's member events: a member registered (create user, team import), given a mobile by an admin,
//     back from leaving, or re-addressed by another (a sign-in email change); CRM reads the member's keys
//     now (no event carries them; only an admin-set mobile is a key) and claims the customers waiting on
//     them;
//   - CRM's own crm.customers_imported.v1: the customers a chunk landed are given to a member who arrived
//     after the chunk read the team (the member's own event may have been handled before the chunk
//     committed).
//
// Identity never calls CRM: this is CRM reading the fact and changing its own records.
//
// Audit: the router's audit middleware records one row per consumed message; the handler annotates it
// ([messaging.AnnotateAudit]) with its own name and the customers each member was given. Each assignment
// also writes the customer's assigned event to the outbox and its assignment history.
//
// arch-test:idempotency-via-aggregate-state — a claim assigns the customer and clears its owner keys in one
// transaction, so a redelivery finds nothing waiting and changes nothing.
type OwnerRelinkSubscriber struct {
	claim ownerClaimer
}

// NewOwnerRelinkSubscriber wires the subscriber.
func NewOwnerRelinkSubscriber(claim ownerClaimer) *OwnerRelinkSubscriber {
	if claim == nil {
		panic("subscribers: NewOwnerRelinkSubscriber handler required")
	}
	return &OwnerRelinkSubscriber{claim: claim}
}

// HandleMembersRegistered is the typed cqrs handler for identity.members_registered.v1.
func (s *OwnerRelinkSubscriber) HandleMembersRegistered(ctx context.Context, evt *identityevents.MembersRegisteredV1) error {
	if len(evt.Items) == 0 {
		return nil
	}
	members := make([]string, len(evt.Items))
	for i, it := range evt.Items {
		members[i] = it.MembershipID.String()
	}
	return s.members(ctx, HandlerOwnerRelinkMembers, evt.TenantIDClaim, members)
}

// HandleProfileUpdated is the typed cqrs handler for identity.membership_profile_updated.v1. Only an update
// that says an admin set (or endorsed) the member's mobile names a new key (lane OW round 1): a designation
// edit, the member's own number or a cleared one claims nothing (the email is not a profile field).
func (s *OwnerRelinkSubscriber) HandleProfileUpdated(ctx context.Context, evt *identityevents.MembershipProfileUpdatedV1) error {
	if !evt.MobileSetByAdmin {
		return nil
	}
	return s.members(ctx, HandlerOwnerRelinkProfile, evt.TenantIDClaim, []string{evt.MembershipID.String()})
}

// HandleReactivated is the typed cqrs handler for identity.membership_reactivated.v1: a leaver matches
// nothing, and matches again once back.
func (s *OwnerRelinkSubscriber) HandleReactivated(ctx context.Context, evt *identityevents.MembershipReactivatedV1) error {
	return s.members(ctx, HandlerOwnerRelinkReactivated, evt.TenantIDClaim, []string{evt.MembershipID.String()})
}

// HandleEmailChanged is the typed cqrs handler for identity.person_email_changed.v1 (lane OW round 1, ruling 3):
// a sign-in email changed by someone other than the member claims the customers waiting on the new address,
// as a reactivation does; the member's own change claims nothing. It is a platform event (no tenant
// envelope to check): a company's change names the membership it re-addressed; a staff change re-addresses
// the person in every company, so it claims for each of their current memberships.
func (s *OwnerRelinkSubscriber) HandleEmailChanged(ctx context.Context, evt *identityevents.PersonEmailChangedV1) error {
	if !evt.ChangedByAnother {
		return nil
	}
	if evt.TenantID != uuid.Nil {
		if evt.MembershipID == uuid.Nil {
			return nil
		}
		out, err := s.claim.Handle(ctx, command.ClaimOwnersCommand{TenantID: tenant.ID(evt.TenantID.String()), Members: []string{evt.MembershipID.String()}})
		return finishOwners(ctx, HandlerOwnerRelinkEmailChanged, out, err)
	}
	out, err := s.claim.ClaimForPerson(ctx, command.ClaimForPersonCommand{PersonID: evt.PersonID.String()})
	return finishOwners(ctx, HandlerOwnerRelinkEmailChanged, out, err)
}

// HandleLeadsImported is the typed cqrs handler for crm.leads_imported.v1: a lead waiting on its owner is claimed
// like an imported customer.
func (s *OwnerRelinkSubscriber) HandleLeadsImported(ctx context.Context, evt *integrationevents.LeadsImportedV1) error {
	return s.HandleCustomersImported(ctx, &integrationevents.CustomersImportedV1{TenantIDClaim: evt.TenantIDClaim, LeadIDs: evt.LeadIDs})
}

// HandleCustomersImported is the typed cqrs handler for crm.customers_imported.v1.
func (s *OwnerRelinkSubscriber) HandleCustomersImported(ctx context.Context, evt *integrationevents.CustomersImportedV1) error {
	if len(evt.LeadIDs) == 0 {
		return nil
	}
	if err := checkOwnerEnvelope(ctx, "customers", evt.TenantIDClaim); err != nil {
		return err
	}
	ids := make([]crmlead.ID, len(evt.LeadIDs))
	for i, id := range evt.LeadIDs {
		ids[i] = crmlead.ID(id.String())
	}
	out, err := s.claim.ClaimWaiting(ctx, command.ClaimWaitingCommand{TenantID: tenant.ID(evt.TenantIDClaim.String()), LeadIDs: ids})
	return finishOwners(ctx, HandlerOwnerRelinkCustomers, out, err)
}

func (s *OwnerRelinkSubscriber) members(ctx context.Context, handler string, tenantID uuid.UUID, members []string) error {
	if err := checkOwnerEnvelope(ctx, "members", tenantID); err != nil {
		return err
	}
	out, err := s.claim.Handle(ctx, command.ClaimOwnersCommand{TenantID: tenant.ID(tenantID.String()), Members: members})
	return finishOwners(ctx, handler, out, err)
}

// checkOwnerEnvelope refuses a message whose envelope tenant is not its payload's.
func checkOwnerEnvelope(ctx context.Context, what string, payloadTenant uuid.UUID) error {
	if envelope, ok := tenancy.FromContext(ctx); !ok || envelope.String() != payloadTenant.String() {
		return messaging.NonRetryable(fmt.Errorf("crm owner relink %s: envelope tenant %q does not match payload tenant %s", what, envelope, payloadTenant))
	}
	return nil
}

// finishOwners annotates the audit row with the customers each member was given and answers the error.
func finishOwners(ctx context.Context, handler string, out command.ClaimOwnersResult, err error) error {
	type claimed struct {
		MembershipID string   `json:"membership_id"`
		LeadIDs      []string `json:"lead_ids"`
	}
	details := struct {
		Claimed []claimed `json:"claimed,omitzero"`
	}{}
	for member, ls := range out.Claimed {
		c := claimed{MembershipID: member}
		for _, id := range ls {
			c.LeadIDs = append(c.LeadIDs, id.String())
		}
		details.Claimed = append(details.Claimed, c)
	}
	slices.SortFunc(details.Claimed, func(a, b claimed) int { return strings.Compare(a.MembershipID, b.MembershipID) })
	messaging.AnnotateAudit(ctx, handler, details)
	if err != nil {
		return fmt.Errorf("crm owner relink: %w", err)
	}
	return nil
}
