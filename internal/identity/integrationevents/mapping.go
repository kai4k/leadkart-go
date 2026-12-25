package integrationevents

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FromDomainEvent translates a recognised domain event into its canonical
// integration event. Called by repository adapters before writing to the
// outbox. Returns [ErrUnknownDomainEvent] for unrecognised types.
//
//nolint:cyclop // Switch dispatcher — one case per recognised domain event. Cyclomatic complexity scales with catalogue size by definition; refactoring into a registry map costs more than it pays.
func FromDomainEvent(d any) (Event, error) {
	switch e := d.(type) {

	// ----- Tenant -----------------------------------------------------

	case tenant.RegisteredEvent:
		// AdminPersonID/AdminMembershipID are absent: the Tenant aggregate
		// doesn't own them. The app service emits a richer event after
		// persisting all three aggregates; this path (isolation/seeds)
		// zeroes the admin fields.
		return TenantRegisteredV1{
			TenantID:      mustParseUUID(e.TenantID.String()),
			Slug:          e.Slug.String(),
			LegalName:     e.LegalName,
			DisplayName:   e.DisplayName,
			AdminEmail:    e.AdminEmail.String(),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case tenant.ActivatedEvent:
		return TenantActivatedV1{
			TenantID:      mustParseUUID(e.TenantID.String()),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case tenant.ProfileUpdatedEvent:
		return TenantProfileUpdatedV1{
			TenantID:       mustParseUUID(e.TenantID.String()),
			OldLegalName:   e.OldLegalName,
			OldDisplayName: e.OldDisplayName,
			NewLegalName:   e.NewLegalName,
			NewDisplayName: e.NewDisplayName,
			OccurredAtUTC:  e.At.UTC(),
		}, nil

	case tenant.StatutoryUpdatedEvent:
		return TenantStatutoryUpdatedV2{
			TenantID:      mustParseUUID(e.TenantID.String()),
			OldGST:        e.OldStatutory.GST().String(),
			OldPAN:        e.OldStatutory.PAN().String(),
			NewGST:        e.NewStatutory.GST().String(),
			NewPAN:        e.NewStatutory.PAN().String(),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case tenant.DisplayPreferencesUpdatedEvent:
		old := e.OldDisplayPreferences
		nu := e.NewDisplayPreferences
		return TenantDisplayPreferencesUpdatedV1{
			TenantID:      mustParseUUID(e.TenantID.String()),
			OldLocale:     old.Locale(),
			OldTimeZone:   old.TimeZone(),
			OldDateFormat: old.DateFormat(),
			OldCurrency:   old.Currency(),
			NewLocale:     nu.Locale(),
			NewTimeZone:   nu.TimeZone(),
			NewDateFormat: nu.DateFormat(),
			NewCurrency:   nu.Currency(),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case tenant.SettingsUpdatedEvent:
		oldP := e.OldSettings.PasswordPolicy()
		newP := e.NewSettings.PasswordPolicy()
		return TenantSettingsUpdatedV1{
			TenantID:             mustParseUUID(e.TenantID.String()),
			OldMinLength:         oldP.MinLength(),
			OldRequireUppercase:  oldP.RequireUppercase(),
			OldRequireLowercase:  oldP.RequireLowercase(),
			OldRequireDigit:      oldP.RequireDigit(),
			OldRequireSymbol:     oldP.RequireSymbol(),
			OldMaxFailedAttempts: oldP.MaxFailedAttempts(),
			OldLockoutMinutes:    oldP.LockoutMinutes(),
			NewMinLength:         newP.MinLength(),
			NewRequireUppercase:  newP.RequireUppercase(),
			NewRequireLowercase:  newP.RequireLowercase(),
			NewRequireDigit:      newP.RequireDigit(),
			NewRequireSymbol:     newP.RequireSymbol(),
			NewMaxFailedAttempts: newP.MaxFailedAttempts(),
			NewLockoutMinutes:    newP.LockoutMinutes(),
			OccurredAtUTC:        e.At.UTC(),
		}, nil

	case tenant.AdminContactUpdatedEvent:
		oldAddr := e.OldAdminContact.Address()
		newAddr := e.NewAdminContact.Address()
		return TenantAdminContactUpdatedV1{
			TenantID:      mustParseUUID(e.TenantID.String()),
			OldPhone:      e.OldAdminContact.Phone().String(),
			OldStreet:     oldAddr.Street(),
			OldCity:       oldAddr.City(),
			OldDistrict:   oldAddr.District(),
			OldState:      oldAddr.State(),
			OldStateCode:  oldAddr.StateCode(),
			OldPincode:    oldAddr.Pincode(),
			NewPhone:      e.NewAdminContact.Phone().String(),
			NewStreet:     newAddr.Street(),
			NewCity:       newAddr.City(),
			NewDistrict:   newAddr.District(),
			NewState:      newAddr.State(),
			NewStateCode:  newAddr.StateCode(),
			NewPincode:    newAddr.Pincode(),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case tenant.SuspendedEvent:
		return TenantSuspendedV1{
			TenantID:      mustParseUUID(e.TenantID.String()),
			Reason:        e.Reason,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	// ----- Person -----------------------------------------------------

	case person.CreatedEvent:
		return PersonCreatedV1{
			PersonID:      mustParseUUID(e.PersonID.String()),
			Email:         e.Email.String(),
			FirstName:     e.FirstName,
			LastName:      e.LastName,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case person.ProfileUpdatedEvent:
		return PersonProfileUpdatedV1{
			PersonID:      mustParseUUID(e.PersonID.String()),
			OldFirstName:  e.OldFirstName,
			OldLastName:   e.OldLastName,
			NewFirstName:  e.NewFirstName,
			NewLastName:   e.NewLastName,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case person.GloballySuspendedEvent:
		return PersonGloballySuspendedV1{
			PersonID:      mustParseUUID(e.PersonID.String()),
			Reason:        e.Reason,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case person.GlobalSuspensionLiftedEvent:
		return PersonGlobalSuspensionLiftedV1{
			PersonID:      mustParseUUID(e.PersonID.String()),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	// ----- Login (ADR 0079 amendment: one login per membership) ------

	case login.PasswordChangedEvent:
		return PersonPasswordChangedV1{
			PersonID:      mustParseUUID(e.Owner.PersonID.String()),
			TenantID:      mustParseUUID(e.Owner.TenantID.String()),
			MembershipID:  e.Owner.MembershipID.String(),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case login.SecurityStampRotatedEvent:
		return PersonSecurityStampRotatedV1{
			PersonID:      mustParseUUID(e.Owner.PersonID.String()),
			TenantID:      mustParseUUID(e.Owner.TenantID.String()),
			MembershipID:  e.Owner.MembershipID.String(),
			Reason:        e.Reason,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case login.PasswordResetByAdminEvent:
		return PersonPasswordResetByAdminV1{
			PersonID:      mustParseUUID(e.Owner.PersonID.String()),
			TenantID:      mustParseUUID(e.Owner.TenantID.String()),
			MembershipID:  e.Owner.MembershipID.String(),
			ResetBy:       mustParseUUID(e.By.String()),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case login.InitialPasswordIssuedEvent:
		return PersonInitialPasswordIssuedV1{
			PersonID:      mustParseUUID(e.Owner.PersonID.String()),
			TenantID:      mustParseUUID(e.Owner.TenantID.String()),
			MembershipID:  e.Owner.MembershipID.String(),
			IssuedBy:      e.By.String(),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case membership.MovedToPersonEvent:
		return PersonEmailChangedV1{
			PersonID:           mustParseUUID(e.FromPersonID.String()),
			MovedToPersonID:    mustParseUUID(e.ToPersonID.String()),
			TenantID:           mustParseUUID(e.TenantID.String()),
			OldEmail:           e.OldEmail,
			NewEmail:           e.NewEmail,
			ChangedBy:          mustParseUUID(e.By.String()),
			RequestID:          e.RequestID,
			NotifyTenantID:     e.TenantID.String(),
			NotifyMembershipID: e.MembershipID.String(),
			MembershipID:       mustParseUUID(e.MembershipID.String()),
			ChangedByAnother:   e.By != e.FromPersonID,
			OccurredAtUTC:      e.At.UTC(),
		}, nil

	case person.EmailChangedEvent:
		return PersonEmailChangedV1{
			PersonID:           mustParseUUID(e.PersonID.String()),
			OldEmail:           e.OldEmail.String(),
			NewEmail:           e.NewEmail.String(),
			ChangedBy:          mustParseUUID(e.By.String()),
			RequestID:          e.RequestID,
			NotifyTenantID:     e.NotifyTenantID,
			NotifyMembershipID: e.NotifyMembershipID,
			ChangedByAnother:   e.By != e.PersonID,
			OccurredAtUTC:      e.At.UTC(),
		}, nil

	case login.AccountLockedEvent:
		return PersonAccountLockedV1{
			PersonID:       mustParseUUID(e.Owner.PersonID.String()),
			TenantID:       mustParseUUID(e.Owner.TenantID.String()),
			MembershipID:   e.Owner.MembershipID.String(),
			LockedUntilUTC: e.LockedUntil.UTC(),
			FailedCount:    e.FailedCount,
			OccurredAtUTC:  e.At.UTC(),
		}, nil

	case login.AccountUnlockedEvent:
		return PersonAccountUnlockedV1{
			PersonID:      mustParseUUID(e.Owner.PersonID.String()),
			TenantID:      mustParseUUID(e.Owner.TenantID.String()),
			MembershipID:  e.Owner.MembershipID.String(),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case person.SessionStartedEvent:
		previous := uuid.Nil
		if !e.PreviousSessionID.IsZero() {
			previous = mustParseUUID(e.PreviousSessionID.String())
		}
		return PersonSessionStartedV1{
			PersonID:            mustParseUUID(e.PersonID.String()),
			SessionID:           mustParseUUID(e.SessionID.String()),
			PreviousSessionID:   previous,
			SessionTenantID:     mustParseUUID(e.Company.TenantID),
			SessionMembershipID: mustParseUUID(e.Company.MembershipID),
			OccurredAtUTC:       e.At.UTC(),
		}, nil

	case person.SessionEndedEvent:
		return PersonSessionEndedV1{
			PersonID:      mustParseUUID(e.PersonID.String()),
			SessionID:     mustParseUUID(e.SessionID.String()),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	// ----- Membership -------------------------------------------------

	case membership.Registered:
		// One member as one event; a repository's drain batches a transaction's with [MembersRegistered].
		evs, err := MembersRegistered([]membership.Registered{e})
		if err != nil {
			return nil, err
		}
		return evs[0], nil

	case membership.SwitchedOffEvent:
		return MembershipSwitchedOffV1{
			MembershipID:  mustParseUUID(e.MembershipID.String()),
			PersonID:      mustParseUUID(e.PersonID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			Reason:        e.Reason,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case membership.ActivatedEvent:
		return MembershipActivatedV1{
			MembershipID:  mustParseUUID(e.MembershipID.String()),
			PersonID:      mustParseUUID(e.PersonID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			Reason:        e.Reason,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case membership.LeftEvent:
		return MembershipLeftV1{
			MembershipID:  mustParseUUID(e.MembershipID.String()),
			PersonID:      mustParseUUID(e.PersonID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			Reason:        e.Reason,
			OccurredAtUTC: e.At.UTC(),
			Handover:      handoverPlanV1(e.Handover),
		}, nil

	case membership.ReactivatedEvent:
		return MembershipReactivatedV1{
			MembershipID:  mustParseUUID(e.MembershipID.String()),
			PersonID:      mustParseUUID(e.PersonID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case membership.RoleAssignedEvent:
		return MembershipRoleAssignedV1{
			MembershipID:  mustParseUUID(e.MembershipID.String()),
			PersonID:      mustParseUUID(e.PersonID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			RoleID:        mustParseUUID(e.RoleID.String()),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case membership.RoleRevokedEvent:
		return MembershipRoleRevokedV1{
			MembershipID:  mustParseUUID(e.MembershipID.String()),
			PersonID:      mustParseUUID(e.PersonID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			RoleID:        mustParseUUID(e.RoleID.String()),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case membership.PermissionsUpdatedEvent:
		return MembershipPermissionsUpdatedV1{
			MembershipID:  mustParseUUID(e.MembershipID.String()),
			PersonID:      mustParseUUID(e.PersonID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case membership.ProfileUpdatedEvent:
		return MembershipProfileUpdatedV1{
			MembershipID:  mustParseUUID(e.MembershipID.String()),
			PersonID:      mustParseUUID(e.PersonID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			Designation:   e.Designation,
			Department:    e.Department,
			StatusMessage: e.StatusMessage,
			MobileChanged: e.MobileChanged, MobileSetByAdmin: e.MobileSetByAdmin,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case membership.ManagerAssignedEvent:
		var prev uuid.UUID
		if !e.PreviousManager.IsZero() {
			prev = mustParseUUID(e.PreviousManager.String())
		}
		return MembershipManagerAssignedV1{
			MembershipID:    mustParseUUID(e.MembershipID.String()),
			PersonID:        mustParseUUID(e.PersonID.String()),
			TenantIDClaim:   mustParseUUID(e.TenantID.String()),
			ManagerID:       mustParseUUID(e.ManagerID.String()),
			PreviousManager: prev,
			OccurredAtUTC:   e.At.UTC(),
		}, nil

	case membership.ManagerRemovedEvent:
		return MembershipManagerRemovedV1{
			MembershipID:    mustParseUUID(e.MembershipID.String()),
			PersonID:        mustParseUUID(e.PersonID.String()),
			TenantIDClaim:   mustParseUUID(e.TenantID.String()),
			PreviousManager: mustParseUUID(e.PreviousManager.String()),
			OccurredAtUTC:   e.At.UTC(),
		}, nil

	// ----- Refresh-token family --------------------------------------

	case refreshtoken.FamilyCreatedEvent:
		return RefreshTokenFamilyCreatedV1{
			FamilyID:      mustParseUUID(e.FamilyID.String()),
			PersonID:      mustParseUUID(e.PersonID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			DeviceLabel:   e.DeviceLabel,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case refreshtoken.RotatedEvent:
		return RefreshTokenRotatedV1{
			FamilyID:           mustParseUUID(e.FamilyID.String()),
			PersonID:           mustParseUUID(e.PersonID.String()),
			TenantIDClaim:      mustParseUUID(e.TenantID.String()),
			ConsumedTokenID:    mustParseUUID(e.ConsumedTokenID.String()),
			NewTokenID:         mustParseUUID(e.NewTokenID.String()),
			NewTokenGeneration: e.NewTokenGeneration,
			OccurredAtUTC:      e.At.UTC(),
		}, nil

	case refreshtoken.RevokedEvent:
		return RefreshTokenFamilyRevokedV1{
			FamilyID:      mustParseUUID(e.FamilyID.String()),
			PersonID:      mustParseUUID(e.PersonID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			Reason:        e.Reason,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	// ----- Role -------------------------------------------------------

	case role.CreatedEvent:
		return RoleCreatedV1{
			RoleID:          mustParseUUID(e.RoleID.String()),
			TenantIDClaim:   mustParseUUID(e.TenantID.String()),
			Name:            e.Name,
			IsSystemDefault: e.IsSystemDefault,
			IsSuperAdmin:    e.IsSuperAdmin,
			HierarchyLevel:  e.HierarchyLevel,
			OccurredAtUTC:   e.At.UTC(),
		}, nil

	case role.RenamedEvent:
		return RoleRenamedV1{
			RoleID:        mustParseUUID(e.RoleID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			OldName:       e.OldName,
			NewName:       e.NewName,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case role.PermissionGrantedEvent:
		return RolePermissionGrantedV1{
			RoleID:        mustParseUUID(e.RoleID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			Permission:    e.Permission,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case role.PermissionRevokedEvent:
		return RolePermissionRevokedV1{
			RoleID:        mustParseUUID(e.RoleID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			Permission:    e.Permission,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case role.DeactivatedEvent:
		return RoleDeactivatedV1{
			RoleID:        mustParseUUID(e.RoleID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			DeactivatedBy: e.By,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case role.ActivatedEvent:
		return RoleReactivatedV1{
			RoleID:        mustParseUUID(e.RoleID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			ReactivatedBy: e.By,
			OccurredAtUTC: e.At.UTC(),
		}, nil

	// ----- Permission requests (ADR 0055) ----------------------------

	case permissionrequest.RequestedEvent:
		return PermissionRequestSubmittedV1{
			RequestID:             mustParseUUID(e.RequestID.String()),
			TenantIDClaim:         mustParseUUID(e.TenantID.String()),
			RequesterMembershipID: mustParseUUID(e.RequesterMembershipID.String()),
			Permission:            e.Permission,
			DurationDays:          e.DurationDays,
			Reason:                e.Reason,
			OccurredAtUTC:         e.At.UTC(),
		}, nil

	case permissionrequest.ApprovedEvent:
		return PermissionRequestApprovedV1{
			RequestID:            mustParseUUID(e.RequestID.String()),
			TenantIDClaim:        mustParseUUID(e.TenantID.String()),
			ApproverMembershipID: mustParseUUID(e.ApproverMembershipID.String()),
			ExpiresAtUTC:         e.ExpiresAt.UTC(),
			OccurredAtUTC:        e.At.UTC(),
		}, nil

	case permissionrequest.DeniedEvent:
		return PermissionRequestDeniedV1{
			RequestID:            mustParseUUID(e.RequestID.String()),
			TenantIDClaim:        mustParseUUID(e.TenantID.String()),
			ApproverMembershipID: mustParseUUID(e.ApproverMembershipID.String()),
			Reason:               e.Reason,
			OccurredAtUTC:        e.At.UTC(),
		}, nil

	case permissionrequest.CancelledEvent:
		out := PermissionRequestCancelledV1{
			RequestID:     mustParseUUID(e.RequestID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			Cause:         string(e.Cause),
			OccurredAtUTC: e.At.UTC(),
		}
		if e.HandoverID != "" {
			out.HandoverID = mustParseUUID(e.HandoverID)
		}
		if !e.CancelledBy.IsZero() {
			out.CancelledBy = mustParseUUID(e.CancelledBy.String())
		}
		return out, nil

	// ----- Email-change requests (ADR 0078) ----------------------------

	case emailchange.RequestedEvent:
		return EmailChangeRequestedV1{
			RequestID:             mustParseUUID(e.RequestID.String()),
			TenantIDClaim:         mustParseUUID(e.TenantID.String()),
			RequesterMembershipID: mustParseUUID(e.RequesterMembershipID.String()),
			PersonID:              mustParseUUID(e.PersonID.String()),
			Approver:              string(e.Approver),
			RequesterRank:         e.RequesterRank,
			OccurredAtUTC:         e.At.UTC(),
		}, nil

	case emailchange.ReroutedEvent:
		return EmailChangeRequestReroutedV1{
			RequestID:             mustParseUUID(e.RequestID.String()),
			TenantIDClaim:         mustParseUUID(e.TenantID.String()),
			RequesterMembershipID: mustParseUUID(e.RequesterMembershipID.String()),
			PersonID:              mustParseUUID(e.PersonID.String()),
			OccurredAtUTC:         e.At.UTC(),
		}, nil

	case emailchange.ApprovedEvent:
		byM, byP := deciderUUIDs(e.DecidedBy)
		return EmailChangeRequestApprovedV1{
			RequestID:           mustParseUUID(e.RequestID.String()),
			TenantIDClaim:       mustParseUUID(e.TenantID.String()),
			PersonID:            mustParseUUID(e.PersonID.String()),
			DecidedByMembership: byM,
			DecidedByPerson:     byP,
			OccurredAtUTC:       e.At.UTC(),
		}, nil

	case emailchange.DeniedEvent:
		byM, byP := deciderUUIDs(e.DecidedBy)
		return EmailChangeRequestDeniedV1{
			RequestID:             mustParseUUID(e.RequestID.String()),
			TenantIDClaim:         mustParseUUID(e.TenantID.String()),
			RequesterMembershipID: mustParseUUID(e.RequesterMembershipID.String()),
			PersonID:              mustParseUUID(e.PersonID.String()),
			DecidedByMembership:   byM,
			DecidedByPerson:       byP,
			Reason:                e.Reason,
			OccurredAtUTC:         e.At.UTC(),
		}, nil

	case emailchange.CancelledEvent:
		out := EmailChangeRequestCancelledV1{
			RequestID:     mustParseUUID(e.RequestID.String()),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			PersonID:      mustParseUUID(e.PersonID.String()),
			Cause:         string(e.Cause),
			OccurredAtUTC: e.At.UTC(),
		}
		if !e.By.IsZero() {
			out.CancelledBy = mustParseUUID(e.By.String())
		}
		return out, nil

	// ----- Role hierarchy edges (ADR 0058 — Wave 9.4) ----------------

	case rolehierarchy.EstablishedEvent:
		var establishedBy uuid.UUID
		if !e.EstablishedByMembershipID.IsZero() {
			establishedBy = mustParseUUID(e.EstablishedByMembershipID.String())
		}
		return RoleHierarchyEdgeEstablishedV1{
			EdgeID:                    mustParseUUID(e.ID.String()),
			TenantIDClaim:             mustParseUUID(e.TenantID.String()),
			ChildRoleID:               mustParseUUID(e.ChildRoleID.String()),
			ParentRoleID:              mustParseUUID(e.ParentRoleID.String()),
			EstablishedByMembershipID: establishedBy,
			Reason:                    e.Reason,
			OccurredAtUTC:             e.At.UTC(),
		}, nil

	case rolehierarchy.RemovedEvent:
		var removedBy uuid.UUID
		if !e.RemovedByMembershipID.IsZero() {
			removedBy = mustParseUUID(e.RemovedByMembershipID.String())
		}
		return RoleHierarchyEdgeRemovedV1{
			EdgeID:                mustParseUUID(e.ID.String()),
			TenantIDClaim:         mustParseUUID(e.TenantID.String()),
			ChildRoleID:           mustParseUUID(e.ChildRoleID.String()),
			ParentRoleID:          mustParseUUID(e.ParentRoleID.String()),
			RemovedByMembershipID: removedBy,
			RemovalReason:         e.Reason,
			OccurredAtUTC:         e.At.UTC(),
		}, nil

	case employeedocument.Added:
		return EmployeeDocumentAddedV1{
			DocumentID:    mustParseUUID(string(e.ID)),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			MembershipID:  mustParseUUID(e.Member.String()),
			Kind:          string(e.Kind),
			OccurredAtUTC: e.At.UTC(),
		}, nil

	case employeedocument.Archived:
		return EmployeeDocumentArchivedV1{
			DocumentID:    mustParseUUID(string(e.ID)),
			TenantIDClaim: mustParseUUID(e.TenantID.String()),
			MembershipID:  mustParseUUID(e.Member.String()),
			Kind:          string(e.Kind),
			OccurredAtUTC: e.At.UTC(),
		}, nil
	}

	return nil, fmt.Errorf("integrationevents: %w: %T", ErrUnknownDomainEvent, d)
}

// ErrUnknownDomainEvent is returned by [FromDomainEvent] for unrecognised
// domain event types — indicates a missing integration-counterpart wiring.
var ErrUnknownDomainEvent = unknownErr("unknown domain event type")

type unknownErr string

func (u unknownErr) Error() string { return string(u) }

// HandoverPlanOf is the wire form of a deactivation's handover plan (nil when there is none): what the
// deactivation event carries, what the hand-over row keeps, and what a retry re-sends (ADR 0077).
func HandoverPlanOf(p membership.HandoverPlan) *MemberHandoverPlan { return handoverPlanV1(p) }

// handoverPlanV1 is the wire form of a deactivation's handover plan; nil when there is none.
func handoverPlanV1(p membership.HandoverPlan) *MemberHandoverPlan {
	if p.IsZero() {
		return nil
	}
	ids := func(in []memberid.ID) []uuid.UUID {
		var out []uuid.UUID
		for _, id := range in {
			out = append(out, mustParseUUID(id.String()))
		}
		return out
	}
	out := &MemberHandoverPlan{
		HandoverID:     mustParseUUID(p.ID),
		To:             string(p.To),
		Reason:         p.Reason,
		LeadCandidates: ids(p.LeadCands),
		TaskCandidates: ids(p.TaskCands),
		LeadReach:      HandoverReach{All: p.LeadReach.All, Team: p.LeadReach.Team},
		TaskReach:      HandoverReach{All: p.TaskReach.All, Team: p.TaskReach.Team},
	}
	if !p.Target.IsZero() {
		out.TargetMembershipID = mustParseUUID(p.Target.String())
	}
	if !p.Manager.IsZero() {
		out.ManagerMembershipID = mustParseUUID(p.Manager.String())
	}
	if !p.RequestedBy.IsZero() {
		out.RequestedBy = mustParseUUID(p.RequestedBy.String())
	}
	if p.OperatorPersonID != "" {
		out.OperatorPersonID = mustParseUUID(p.OperatorPersonID.String())
	}
	return out
}

// mustParseUUID panics on a malformed UUID. Domain IDs are minted via
// ids.NewV7 (RFC 9562); a parse failure means the aggregate used a
// non-canonical ID path — fail-fast per coding-standards.md.
// deciderUUIDs is a request decider as the wire's two optional ids (one is set).
func deciderUUIDs(d emailchange.Decider) (byMembership, byPerson uuid.UUID) {
	if !d.Membership.IsZero() {
		byMembership = mustParseUUID(d.Membership.String())
	}
	if !d.Person.IsZero() {
		byPerson = mustParseUUID(d.Person.String())
	}
	return byMembership, byPerson
}

func mustParseUUID(s string) uuid.UUID {
	u, err := uuid.Parse(s)
	if err != nil {
		panic(fmt.Sprintf("integrationevents: malformed UUID %q: %v", s, err))
	}
	return u
}
