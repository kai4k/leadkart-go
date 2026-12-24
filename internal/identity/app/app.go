// Package app holds the Identity Application facade.
//
// Per TDL Wild Workouts canonical layout: an Application{Commands,
// Queries} struct aggregates concrete handler structs as fields. HTTP
// + future gRPC + future CLI ports call `app.Commands.X.Handle(...)`
// directly — no service interface, no mediator.
//
// Composition root (cmd/api/main.go) builds an Application by wiring
// concrete adapters into each handler's constructor + assembling the
// facade. Tests typically construct a partial Application with fakes
// for the handlers under test.
package app

import (
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// Application is the Identity facade. Every external port (HTTP,
// future gRPC, event subscribers) takes an Application and dispatches
// directly into its handler fields.
type Application struct {
	Commands Commands
	Queries  Queries
}

// Commands aggregates all Identity command handlers. One field per
// use case. New use cases extend this struct, never reach into a
// shared service abstraction.
type Commands struct {
	RegisterTenant command.RegisterTenantHandler
	Login          command.LoginHandler
	// SignInCaptcha issues and checks the sign-in captcha; nil with no key (ADR 0093).
	SignInCaptcha *command.SignInCaptcha
	ChooseCompany command.ChooseCompanyHandler
	SwitchCompany command.SwitchCompanyHandler
	// Staff two-step sign-in (production lane Task 14).
	MfaLogin            command.MfaLoginHandler
	MfaEnrolment        command.MfaEnrolmentHandler
	MfaEnrolmentConfirm command.MfaEnrolmentConfirmHandler
	// Signed-in second factor (production lane Task 15): step-up, self enrolment, recovery codes, and
	// LeadKart staff's reset.
	StepUp                command.StepUpHandler
	MeMfaEnrolment        command.MeMfaEnrolmentHandler
	MeMfaEnrolmentConfirm command.MeMfaEnrolmentConfirmHandler
	MfaRecoveryCodes      command.MfaRecoveryCodesHandler
	MfaReset              command.MfaResetHandler
	Refresh               command.RefreshHandler
	Logout                command.LogoutHandler
	SavePreferences       command.SavePreferencesHandler
	ChangePassword        command.ChangePasswordHandler
	RevokeSession         command.RevokeSessionHandler
	RevokeAllSessions     command.RevokeAllSessionsHandler

	// Tenant management.
	UpdateTenantProfile            command.UpdateTenantProfileHandler
	UpdateTenantStatutory          command.UpdateTenantStatutoryHandler
	AddDrugLicence                 command.AddDrugLicenceHandler
	EditDrugLicence                command.EditDrugLicenceHandler
	SetDrugLicenceActive           command.SetDrugLicenceActiveHandler
	UpdateTenantAdminContact       command.UpdateTenantAdminContactHandler
	UpdateTenantSettings           command.UpdateTenantSettingsHandler
	UpdateTenantDisplayPreferences command.UpdateTenantDisplayPreferencesHandler
	SuspendTenant                  command.SuspendTenantHandler
	ActivateTenant                 command.ActivateTenantHandler

	// User (Membership) management.
	UpdateUserProfile              command.UpdateUserProfileHandler
	SetEmployment                  command.SetEmploymentHandler
	SwitchOffUser                  command.SwitchOffUserHandler
	MarkMemberLeft                 command.MarkMemberLeftHandler
	RetryHandover                  command.RetryHandoverHandler
	ReactivateUser                 command.ReactivateUserHandler
	ActivateUsers                  command.ActivateUsersHandler
	AssignUserRole                 command.AssignUserRoleHandler
	RevokeUserRole                 command.RevokeUserRoleHandler
	ReplaceUserPermissionOverrides command.ReplaceUserPermissionOverridesHandler
	AssignUserManager              command.AssignUserManagerHandler
	RemoveUserManager              command.RemoveUserManagerHandler
	TransferReports                command.TransferReportsHandler
	CreateUser                     command.CreateUserHandler
	ImportMembers                  command.ImportMembersHandler

	// Role management.
	CreateRole             command.CreateRoleHandler
	UpdateRole             command.UpdateRoleHandler
	DeactivateRole         command.DeactivateRoleHandler
	ReactivateRole         command.ReactivateRoleHandler
	ReplaceRolePermissions command.ReplaceRolePermissionsHandler
	GrantRolePermission    command.GrantRolePermissionHandler
	RevokeRolePermission   command.RevokeRolePermissionHandler
	SetRoleParent          command.SetRoleParentHandler // ADR 0054

	// Platform — cross-tenant Person + tenant ops.
	GlobalSuspendPerson        command.GlobalSuspendPersonHandler
	LiftPersonGlobalSuspension command.LiftPersonGlobalSuspensionHandler
	UpdatePersonProfile        command.UpdatePersonProfileHandler

	// Platform — impersonation sessions.
	CreateImpersonationSession command.CreateImpersonationSessionHandler
	EndImpersonationSession    command.EndImpersonationSessionHandler

	// Permission-elevation approval workflow (ADR 0055).
	RequestPermissionElevation command.RequestPermissionElevationHandler
	ApprovePermissionRequest   command.ApprovePermissionRequestHandler
	DenyPermissionRequest      command.DenyPermissionRequestHandler
	CancelPermissionRequest    command.CancelPermissionRequestHandler
	// AuthorizePermissionRequestView decides who may read one request;
	// ListDecidablePermissionRequests is the approver queue (both are reads
	// that share the authority facts loader, so they live with the commands).
	AuthorizePermissionRequestView  command.AuthorizePermissionRequestViewHandler
	ListDecidablePermissionRequests command.ListDecidablePermissionRequestsHandler

	// Admin-managed sign-in (ADR 0078): an admin's password reset and email edit
	// (company and staff), and the email-change request workflow. The approver queues
	// are queries (OldestDecidablePermissionRequests, DecidableEmailChangeRequests); the
	// single read decided by authority shares the facts loader, so it lives with the commands.
	AdminResetPassword              command.AdminResetPasswordHandler
	PlatformResetPassword           command.PlatformResetPasswordHandler
	ChangeUserEmail                 command.ChangeUserEmailHandler
	ChangePersonEmail               command.ChangePersonEmailHandler
	CreateEmailChangeRequest        command.CreateEmailChangeRequestHandler
	CancelEmailChangeRequest        command.CancelEmailChangeRequestHandler
	DecideEmailChangeRequest        command.DecideEmailChangeRequestHandler
	StaffDecideEmailChangeRequest   command.StaffDecideEmailChangeRequestHandler
	AuthorizeEmailChangeRequestView command.AuthorizeEmailChangeRequestViewHandler

	// Saved list views: a member's own and their team's.
	SavedViews command.SavedViewCommands
}

// Queries aggregates all Identity query handlers. Read-side only — no
// state mutation. Mirrors the [Commands] composition shape.
type Queries struct {
	ListSessions         query.ListSessionsHandler
	CompanyChoices       query.CompanyChoicesHandler
	GetMyCompanies       query.GetMyCompaniesHandler
	GetPreferences       query.GetPreferencesHandler
	GetCapabilities      query.CachedGetCapabilitiesHandler
	MfaStatus            query.MfaStatusHandler
	GetOwnPasswordPolicy query.GetOwnPasswordPolicyHandler
	GetTenant            query.GetTenantHandler
	GetTenantBySlug      query.GetTenantBySlugHandler
	GetUser              query.GetUserHandler
	GetUserOverrides     query.GetUserOverridesHandler
	GetReportingHistory  query.GetReportingHistoryHandler
	GetHandover          query.GetHandoverHandler
	GetHandovers         query.GetHandoversHandler
	HandoverPreview      query.HandoverPreviewHandler
	ResolveMemberNames   query.ResolveMemberNamesHandler
	SearchMembers        query.SearchMembersHandler
	ListUsers            query.ListUsersHandler
	ListUsersPaged       query.ListUsersPagedHandler
	CountUsersByStatus   query.CountUsersByStatusHandler
	GetRole              query.GetRoleHandler
	ListRoles            query.ListRolesHandler
	// CountRoleHolders is the active-holder count per role the roles read adds for a roster reader (C4-1).
	CountRoleHolders      query.CountRoleHoldersHandler
	GetPerson             query.GetPersonHandler
	GetPersonByEmail      query.GetPersonByEmailHandler
	ListPersonMemberships query.ListPersonMembershipsHandler
	// ListTenantsPage is the operator's companies list: keyset page, status and name filters, status counts (C3-3).
	ListTenantsPage           query.ListTenantsPageHandler
	ListImpersonationSessions query.ListImpersonationSessionsHandler
	PlatformStats             query.CachedPlatformStatsHandler
	Search                    query.CachedSearchHandler
	ListAuditEventsByTenant   query.ListAuditEventsByTenantHandler
	ListPlatformAccess        query.ListPlatformAccessHandler
	ListAuditEventsByUser     query.ListAuditEventsByUserHandler

	// Permission-elevation approval workflow (ADR 0055).
	GetPermissionRequest     query.GetPermissionRequestHandler
	ListMyPermissionRequests query.ListMyPermissionRequestsHandler

	// Email-change requests (ADR 0078): one request, the requester's history and the
	// staff queue.
	GetEmailChangeRequest        query.GetEmailChangeRequestHandler
	ListMyEmailChangeRequests    query.ListMyEmailChangeRequestsHandler
	ListStaffEmailChangeRequests query.ListStaffEmailChangeRequestsHandler

	// The approver queues the Home and the credentials surface read (decided by authority).
	OldestDecidablePermissionRequests query.OldestDecidablePermissionRequestsHandler
	DecidableEmailChangeRequests      query.DecidableEmailChangeRequestsHandler

	// What other modules ask Identity (design 4.1, 4.5): the answers and the rules stay here.
	CompanyGST                  query.CompanyGSTHandler
	CompanyName                 query.CompanyNameHandler
	CompanyProfile              query.CompanyProfileHandler
	CompanyGaps                 query.CompanyGapsHandler
	CompanyLicences             query.CompanyLicencesHandler
	ValidLicences               query.ValidLicencesHandler
	IsCurrentMember             query.IsCurrentMemberHandler
	Ancestors                   query.AncestorsHandler
	RankedHolders               query.RankedHoldersHandler
	ActiveHoldersOf             query.ActiveHoldersOfHandler
	MayWork                     query.MayWorkHandler
	TargetPeople                query.TargetPeopleHandler
	EmailChangeApprovers        query.EmailChangeApproversHandler
	SignedInElsewhereRecipients query.SignedInElsewhereRecipientsHandler

	// SavedViews is the views a member opens a list with.
	SavedViews query.SavedViewsHandler
}
