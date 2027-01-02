// Package ports holds Identity inbound concretes per TDL canon — HTTP
// handlers (and future event subscribers) that translate external
// requests into Application command/query calls.
package ports

import (
	"encoding/json"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/lifecycle"
)

// ----- RegisterTenant --------------------------------------------------------

// RegisterTenantRequest is the POST /api/v1/tenants body.
//
// snake_case mirrors the .NET Web API so one frontend talks to either
// backend. Validation lives in the handler; DTOs carry shape only.
type RegisterTenantRequest struct {
	Slug           string `json:"slug"`
	LegalName      string `json:"legal_name"`
	DisplayName    string `json:"display_name"`
	AdminEmail     string `json:"admin_email"`
	AdminPassword  string `json:"admin_password"`
	AdminFirstName string `json:"admin_first_name"`
	AdminLastName  string `json:"admin_last_name"`
}

// RegisterTenantResponse is the 201 body — IDs only; fetch the rest via
// GET /api/v1/tenants/{id}.
type RegisterTenantResponse struct {
	TenantID     string `json:"tenant_id"`
	PersonID     string `json:"person_id"`
	MembershipID string `json:"membership_id"`
}

// ----- Login -----------------------------------------------------------------

// LoginRequest — POST /api/v1/auth/login.
//
// No tenant_slug field: a person who may sign in to one company gets a session
// there; one who may sign in to several gets 403 company_choice_required and
// chooses (ADR 0079, [CompanyChoiceRequest]).
type LoginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	// DeviceLabel is optional; when empty the handler derives it
	// (User-Agent → RemoteAddr → "Unknown device", see resolveDeviceLabel).
	DeviceLabel string `json:"device_label,omitzero"`
	// Captcha is the solved sign-in challenge, as the ALTCHA widget submits it (ADR 0093).
	// Needed only when the deployment requires one.
	Captcha string `json:"captcha,omitzero"`
}

// LoginResponse doubles as the refresh response.
//
// Refresh-token plaintext is in the BODY (not a cookie) for bearer
// clients; the BFF converts it to an HttpOnly cookie (security.md "BFF
// cookie"). MustChangePassword is the BRD forced-rotation flag — the
// frontend MUST route to change-password when true. It is always present on
// login AND refresh (the API enforces it too: the access token carries it and
// every route outside the pinned allowlist answers 403 password_change_required).
type LoginResponse struct {
	AccessToken          string    `json:"access_token"`
	RefreshToken         string    `json:"refresh_token"`
	AccessTokenExpiresAt time.Time `json:"access_token_expires_at"`
	TokenType            string    `json:"token_type"` // always "Bearer"
	MustChangePassword   bool      `json:"must_change_password"`
	// DeviceToken is the known-browser token a full sign-in answers (new or renewed; ADR 0079 amendment):
	// the BFF keeps it in an httpOnly cookie and sends it back as the X-Device-Token header. A secret,
	// never logged. Absent on a refresh and on a company switch.
	DeviceToken string `json:"device_token,omitempty"`
}

// ----- Company choice (ADR 0079) --------------------------------------------

// CompanyOptionDto is one company a company choice offers.
type CompanyOptionDto struct {
	MembershipID string `json:"membership_id"`
	TenantID     string `json:"tenant_id"`
	CompanyName  string `json:"company_name"`
}

// CompanyChoiceRequiredProblem is the 403 company_choice_required answer of POST
// /api/v1/auth/login for a person who may sign in to more than one company (Auth0's
// mfa_required shape): the RFC 9457 problem plus the token to exchange, when it expires and
// the companies it offers, by name. No session exists yet.
type CompanyChoiceRequiredProblem struct {
	httpanswer.Problem

	CompanyChoiceToken string             `json:"company_choice_token"`
	ExpiresAt          time.Time          `json:"expires_at"`
	Companies          []CompanyOptionDto `json:"companies"`
}

// CompanyChoiceListRequest — POST /api/v1/auth/login/companies: the companies a
// company-choice token still offers (a POST so the token never rides in a URL).
type CompanyChoiceListRequest struct {
	CompanyChoiceToken string `json:"company_choice_token"`
}

// CompanyChoiceListResponse is the 200 of POST /api/v1/auth/login/companies: the offered
// companies whose members may still sign in, by name, and when the token expires.
type CompanyChoiceListResponse struct {
	Companies []CompanyOptionDto `json:"companies"`
	ExpiresAt time.Time          `json:"expires_at"`
}

// CompanyChoiceRequest — POST /api/v1/auth/login/company: exchanges a company-choice token
// for a session in the membership chosen. The 200 is a [LoginResponse].
type CompanyChoiceRequest struct {
	CompanyChoiceToken string `json:"company_choice_token"`
	MembershipID       string `json:"membership_id"`
	// DeviceLabel is optional; when empty the handler derives it, as for the login.
	DeviceLabel string `json:"device_label,omitzero"`
}

// SwitchCompanyRequest — POST /api/v1/auth/company-switches: moves the caller's one session to
// another company they are Active in (ADR 0079). The 200 is a [LoginResponse].
type SwitchCompanyRequest struct {
	MembershipID string `json:"membership_id"`
}

// ----- Refresh ---------------------------------------------------------------

// RefreshRequest — POST /api/v1/auth/refresh.
type RefreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// ----- Logout ----------------------------------------------------------------

// LogoutRequest — POST /api/v1/auth/logout. Idempotent.
type LogoutRequest struct {
	RefreshToken string `json:"refresh_token"`
	Reason       string `json:"reason,omitzero"`
}

// ----- ChangePassword --------------------------------------------------------

// ChangePasswordRequest — POST /api/v1/auth/change-password.
// Authenticated; PersonID from the JWT, not the body. The current
// password MUST be verified even when authenticated, else a stolen
// access token = account takeover (security.md "Password change").
type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// ----- Preferences (GET/PUT /v1/auth/me/preferences) -----------------------

// PreferencesRequest is the PUT body: the signed-in person's whole look (a full replace, so
// every key is required). Per person, not per company.
type PreferencesRequest struct {
	Palette      string `json:"palette"`
	Mode         string `json:"mode"`
	Dock         string `json:"dock"`
	AutoHideDock bool   `json:"auto_hide_dock"`
	Density      string `json:"density"`
	Transparency string `json:"transparency"`
	Shortcuts    bool   `json:"shortcuts"`
}

// PreferencesDto is the response of GET and PUT: the look, plus when it was saved. GET always
// answers 200; updated_at is null when the person never saved a look (the values are then the
// server defaults, and the device's own look should be pushed with PUT).
type PreferencesDto struct {
	PreferencesRequest
	UpdatedAt *time.Time `json:"updated_at"`
}

// ----- Audit-log reads (GET /v1/auth/me/activity, GET /v1/tenants/{id}/audit/events) ----

// AuditEventDto is one audit-log row per ADR 0027 (outbox doubles as
// audit): action + timestamp + outcome, plus raw-JSON payload.
type AuditEventDto struct {
	ID      string `json:"id"`
	Action  string `json:"action"`
	ActorID string `json:"actor_id,omitzero"`
	// ActorMembershipID and ActorName (C4-2) say which member of the company did it: the membership
	// id the actor= filter and GET /users/names speak, and the display name (a member who has left
	// keeps theirs). Both are omitted for a system event and for a support row.
	ActorMembershipID string `json:"actor_membership_id,omitzero"`
	ActorName         string `json:"actor_name,omitzero"`
	// ChangedBySupport is true when LeadKart support acted in an impersonation session;
	// the operator person id is then not shown on the tenant feed.
	ChangedBySupport bool            `json:"changed_by_support,omitzero"`
	TenantID         string          `json:"tenant_id,omitzero"`
	CorrelationID    string          `json:"correlation_id,omitzero"`
	OccurredAt       time.Time       `json:"occurred_at"`
	DurationMs       int64           `json:"duration_ms"`
	Succeeded        bool            `json:"succeeded"`
	FailureReason    string          `json:"failure_reason,omitzero"`
	Payload          json.RawMessage `json:"payload,omitzero"`
}

// ListAuditEventsResponse — keyset-paginated per ADR 0038. events[]
// always non-nil; next_cursor empty on the last page.
type ListAuditEventsResponse struct {
	Events     []AuditEventDto `json:"events"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor,omitzero"`
	// Sort is the applied order, always `created:desc`.
	Sort string `json:"sort"`
}

// PlatformAccessDto is one row of the platform-access trail (ADR 0076 P4): a request a LeadKart
// operator ran in a company through the operator scope.
type PlatformAccessDto struct {
	ID               string `json:"id"`
	Kind             string `json:"kind"` // "read" or "write"
	OperatorPersonID string `json:"operator_person_id"`
	// OperatorName is the staff member's display name (C4-2); omitted when none is on file. Only
	// this platform trail names staff: a company feed shows that support acted, never who.
	OperatorName string `json:"operator_name,omitzero"`
	TenantID     string `json:"tenant_id"`
	// TenantDisplayName names the company beside tenant_id (RW3-1); omitted when it is unknown.
	TenantDisplayName string `json:"tenant_display_name,omitzero"`
	Method            string `json:"method"`
	// Route is the matched pattern, e.g. "GET /api/v1/users/{userId}", never the raw path.
	Route      string            `json:"route"`
	PathIDs    map[string]string `json:"path_ids,omitzero"`
	Status     int               `json:"status"`
	Reason     string            `json:"reason"`
	OccurredAt time.Time         `json:"occurred_at"`
	DurationMs int64             `json:"duration_ms"`
}

// ListPlatformAccessResponse — keyset-paginated per ADR 0038, newest first.
type ListPlatformAccessResponse struct {
	Entries    []PlatformAccessDto `json:"entries"`
	HasMore    bool                `json:"has_more"`
	NextCursor string              `json:"next_cursor,omitzero"`
}

// ----- Omni-search (GET /v1/search) ------------------------------------------

// SearchResponse — GET /v1/search omni-search per ADR 0040. Both slices
// always non-nil. has_partial=true means a sub-query exceeded its 200ms
// per-category timeout; render what's there.
type SearchResponse struct {
	Persons    []SearchPersonHit `json:"persons"`
	Tenants    []SearchTenantHit `json:"tenants"`
	HasPartial bool              `json:"has_partial"`
	// PersonsHasMore and TenantsHasMore: the category matched more than `limit`.
	PersonsHasMore bool `json:"persons_has_more"`
	TenantsHasMore bool `json:"tenants_has_more"`
}

// SearchPersonHit is one persons-category match.
type SearchPersonHit struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	FirstName string    `json:"first_name"`
	LastName  string    `json:"last_name"`
	CreatedAt time.Time `json:"created_at"`
}

// SearchTenantHit is one tenants-category match.
type SearchTenantHit struct {
	ID          string    `json:"id"`
	Slug        string    `json:"slug"`
	LegalName   string    `json:"legal_name"`
	DisplayName string    `json:"display_name"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
}

// ----- Capabilities (GET /v1/auth/me/capabilities) ---------------------------

// CapabilitiesDto is the GET /v1/auth/me/capabilities shape — the
// resolved permission/role/profile bundle (Auth0 /userinfo + MS Graph
// /me). See handleGetCapabilities for field provenance and derivation.
//
// permissions and roles are always non-nil ([] for a fresh member);
// each role carries is_super_admin so the frontend renders the
// SuperAdmin chip without re-parsing permissions.
type CapabilitiesDto struct {
	PersonID     string `json:"person_id"`
	MembershipID string `json:"membership_id"`
	TenantID     string `json:"tenant_id"`
	TenantSlug   string `json:"tenant_slug"`
	Email        string `json:"email,omitzero"`
	FirstName    string `json:"first_name,omitzero"`
	LastName     string `json:"last_name,omitzero"`
	IsPlatform   bool   `json:"is_platform"`
	IsSuperUser  bool   `json:"is_super_user"`
	// MustChangePassword mirrors the access token's flag: true while the person
	// holds a temporary credential. A token with it reaches only change-password
	// and this endpoint, so the front-end reads it here to render the forced screen.
	MustChangePassword bool     `json:"must_change_password"`
	Permissions        []string `json:"permissions"`
	// EffectivePermissions: every catalogue permission the caller satisfies
	// in their own tenant (tenant.admin expanded) — UI gating reads this.
	EffectivePermissions []string            `json:"effective_permissions"`
	Roles                []CapabilityRoleDto `json:"roles"`
	// Rank / Tier: ADR 0069 seniority (0 = owner ... 99 = none; lower is more
	// senior) and its band (owner|admin|manager|team_lead|user), from the rank
	// claim through the same Actor the policy uses. A token without the claim
	// reads as 99 / user. The UI hides actions on members whose rank is not
	// strictly greater than this (owners: also on owners).
	Rank int    `json:"rank"`
	Tier string `json:"tier"`
	// PasswordPolicy is the policy of the CALLER'S OWN tenant (the token's tenant,
	// never an operator's acted-on scope), the same one change-password enforces, so
	// the change-password page (the forced-change screen included) can show the rules
	// before the first attempt. Read fresh, not from the capabilities cache.
	PasswordPolicy PasswordRulesDto `json:"password_policy"`
	// Impersonation is present ONLY when the token is an impersonation session's
	// own token: it names the session the token belongs to and the company it acts
	// in, so a reloaded page (or a tab whose session was replaced by another tab's)
	// can print "Impersonating <company>" without keeping the name in memory. The
	// name is the tenant's CURRENT display name, read fresh (never from the
	// capabilities cache). It carries nothing about any other session.
	Impersonation *ImpersonationContextDto `json:"impersonation,omitzero"`
	// Companies are the caller's companies they may switch to (ADR 0079): the ones they are
	// Active in whose members may sign in now, the current one included, by name. Read fresh
	// (never from the capabilities cache). Empty for an impersonation token (a session acts in
	// one company only) and when the list cannot be read.
	Companies []CompanyOptionDto `json:"companies"`
	// Mfa is the caller's second factor and the session's last step-up (staff two-step sign-in): the
	// web asks for a step-up before entering another company when the pair asks it (required or
	// enrolled) and step_up_at is over 5 minutes old. Read fresh.
	Mfa CapabilitiesMfaDto `json:"mfa"`
}

// ImpersonationContextDto is the session an impersonation token belongs to.
type ImpersonationContextDto struct {
	SessionID         string `json:"session_id"`
	TenantDisplayName string `json:"tenant_display_name"`
}

// PasswordRulesDto is the password policy as a member sees it: the rules a new
// password must satisfy, under the same names as the rule codes of the 422
// password_policy_violation answer. min_length counts characters (Unicode code
// points); max_length is a size bound in BYTES (a password over it fails the rule
// max_length); a class is a rule only when its flag is true.
type PasswordRulesDto struct {
	MinLength         int  `json:"min_length"`
	MaxLength         int  `json:"max_length"`
	RequiresUppercase bool `json:"requires_uppercase"`
	RequiresLowercase bool `json:"requires_lowercase"`
	RequiresDigit     bool `json:"requires_digit"`
	RequiresSymbol    bool `json:"requires_symbol"`
}

// CapabilityRoleDto is one role inside the capabilities bundle: display
// name + is_super_admin for the SuperAdmin chip.
type CapabilityRoleDto struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	IsSuperAdmin bool   `json:"is_super_admin"`
}

// ----- User management -------------------------------------------------------

// UserDto is a Membership composed with its Person's identity fields.
// "User" in HTTP vocabulary = one (Person, Tenant) Membership row.
type UserDto struct {
	MembershipID  string    `json:"membership_id"`
	PersonID      string    `json:"person_id"`
	TenantID      string    `json:"tenant_id"`
	Email         string    `json:"email"`
	FirstName     string    `json:"first_name"`
	LastName      string    `json:"last_name"`
	Status        string    `json:"status"`
	Designation   string    `json:"designation,omitzero"`
	Department    string    `json:"department,omitzero"`
	StatusMessage string    `json:"status_message,omitzero"`
	JoinedAt      time.Time `json:"joined_at,omitzero"`
	// JoinedOn (YYYY-MM-DD) and EmploymentType are the employment record; absent until recorded.
	JoinedOn       string    `json:"joined_on,omitzero"`
	EmploymentType string    `json:"employment_type,omitzero"`
	LeftAt         time.Time `json:"left_at,omitzero"`
	ReportsTo      string    `json:"reports_to,omitzero"`
	RoleIDs        []string  `json:"role_ids"`
	// Mobile is the member's mobile (E.164), present for the member themselves and for a caller who
	// may manage the team (identity.users.update); absent for everyone else and when there is none.
	Mobile string `json:"mobile,omitzero"`
	// TenantDisplayName and TenantSlug name the company beside tenant_id; present on
	// GET /platform/persons/{id}/memberships only (RW3-1), omitted when the company is unknown.
	TenantDisplayName string `json:"tenant_display_name,omitzero"`
	TenantSlug        string `json:"tenant_slug,omitzero"`
	// PermissionOverrides is present on the single-user read GET /users/{id} only,
	// and only for a caller who may change them; absent for everyone else.
	PermissionOverrides *UserPermissionOverridesDto `json:"permission_overrides,omitzero"`
	// OverridesVersion is present exactly when PermissionOverrides is: an opaque
	// token for the live overrides returned beside it. PATCH .../permission-overrides
	// must send it back and is applied only while the live overrides still have it.
	OverridesVersion string `json:"overrides_version,omitzero"`
	// Handover is present on the single-user read of a member who was deactivated with a handover plan.
	Handover *UserHandoverDto `json:"handover,omitzero"`
}

// ListUsersResponse — GET /api/v1/users. Keyset-paginated per ADR 0038.
// No total count (O(n) under RLS); the frontend drives "load more" off
// has_more.
type ListUsersResponse struct {
	Users      []UserDto `json:"users"`
	HasMore    bool      `json:"has_more"`
	NextCursor string    `json:"next_cursor,omitzero"`
	// StatusCounts is on the first page only (no cursor): members per status, for
	// the status chips. It is the whole tenant's count whatever ?status= is.
	StatusCounts *UserStatusCountsDto `json:"status_counts,omitzero"`
}

// UpdateUserProfileRequest — PATCH /api/v1/users/{userId}/profile.
type UpdateUserProfileRequest struct {
	Designation   string `json:"designation"`
	Department    string `json:"department"`
	StatusMessage string `json:"status_message"`
	// Mobile is optional: absent or null leaves the stored one, "" clears it. Changing another
	// member's is the Administrator tier's (403 admin_tier_required below it). Who sets it is stored
	// with it: the Administrator tier and staff set an admin-set number (an owner of imported
	// customers); a member below the tier sets only their own, which names nothing until an admin
	// re-saves it (lane OW round 1).
	Mobile *string `json:"mobile" optional:"true"`
}

// SetEmploymentRequest — PUT /api/v1/users/{userId}/employment-details. Both are sent: "" clears.
type SetEmploymentRequest struct {
	JoinedOn       string `json:"joined_on"`
	EmploymentType string `json:"employment_type"`
}

// SwitchOffUserRequest — POST /api/v1/users/{userId}/switch-offs (ADR 0079).
// Reason MUST be non-empty per data-retention.md audit canon.
type SwitchOffUserRequest struct {
	Reason string `json:"reason"`
}

// ActivateUsersRequest — POST /api/v1/users/activations (ADR 0079): exactly one of
// membership_ids (1 to 50 distinct ids) or all_inactive (every switched-off member, 50 a call).
// Reason is optional.
type ActivateUsersRequest struct {
	MembershipIDs []string `json:"membership_ids"`
	AllInactive   bool     `json:"all_inactive"`
	Reason        string   `json:"reason,omitempty"`
}

// ActivateUsersResponse — the 200 of a bulk activation: each activated member once, named
// (pre-flight F3), with the temporary password shown once (never stored in clear, never logged)
// when their person is Active in no other company; the named members not activated and why;
// how many the caller may still activate (remaining) and how many switched-off members they may
// not (not_allowed, all_inactive only).
type ActivateUsersResponse struct {
	Activated  []ActivatedUserDto `json:"activated"`
	Skipped    []SkippedUserDto   `json:"skipped"`
	Remaining  int                `json:"remaining"`
	NotAllowed int                `json:"not_allowed"`
}

// ActivatedUserDto is one activated member with the temporary password of their login in the
// company, shown once (ADR 0079 amendment: every activated member gets one).
type ActivatedUserDto struct {
	MembershipID      string `json:"membership_id"`
	Name              string `json:"name"`
	Email             string `json:"email"`
	TemporaryPassword string `json:"temporary_password"`
}

// SkippedUserDto is one named member not activated: code not_inactive, left, not_found,
// insufficient_rank, forbidden or changed.
type SkippedUserDto struct {
	MembershipID string `json:"membership_id"`
	Code         string `json:"code"`
	// Name and Email name the member (review M5); absent for not_found (no member of the company).
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

// MarkUserLeftRequest — POST /api/v1/users/{userId}/departures (ADR 0079).
// Reason MUST be non-empty per data-retention.md audit canon.
type MarkUserLeftRequest struct {
	Reason string `json:"reason"`
	// Handover says where the leaver's work and reports go (ADR 0077). Absent means the team lead.
	Handover *HandoverRequestDto `json:"handover,omitzero"`
}

// HandoverRequestDto is the plan the admin chose in the mark-as-left dialog.
type HandoverRequestDto struct {
	Work HandoverWorkDto `json:"work"`
	// ReportsToMembershipID is the new manager of the leaver's direct reports; absent means the team lead.
	ReportsToMembershipID string `json:"reports_to_membership_id,omitzero"`
}

// HandoverWorkDto names who the leaver's work goes to: To is manager (default), member or auto;
// MembershipID is required for member.
type HandoverWorkDto struct {
	To           string `json:"to,omitzero"`
	MembershipID string `json:"membership_id,omitzero"`
}

// UserHandoverDto is what became of a deactivated member's work, on GET /users/{id} (ADR 0077).
// Status is running until every kind reported, then done, or needs_owner when records stayed behind.
type UserHandoverDto struct {
	ID                string                  `json:"id"`
	Status            string                  `json:"status"`
	RequestsCancelled int                     `json:"requests_cancelled"`
	Reports           HandoverReportsDto      `json:"reports"`
	Work              []HandoverWorkResultDto `json:"work"`
}

// HandoverReportsDto is where the leaver's direct reports went.
type HandoverReportsDto struct {
	To      string `json:"to,omitzero"`
	Moved   int    `json:"moved"`
	Skipped int    `json:"skipped"`
}

// HandoverWorkResultDto is one kind of work (leads, tasks) once its module reported; absent while running.
type HandoverWorkResultDto struct {
	Kind     string `json:"kind"`
	To       string `json:"to,omitzero"`
	Chosen   string `json:"chosen"`
	Assigned int    `json:"assigned"`
	Left     int    `json:"left"`
}

// HandoverPreviewDto — GET /api/v1/users/{userId}/handover-previews: what deactivating the member would do.
// EffectiveManager is the team lead the reports go to by default; WorkManager is who "the team lead"
// means for the work (the nearest member up the chain, else an owner, who may take leads and tasks
// inside the caller's scope), absent when nobody may.
type HandoverPreviewDto struct {
	EffectiveManager      string `json:"effective_manager,omitzero"`
	WorkManager           string `json:"work_manager,omitzero"`
	DirectReports         int    `json:"direct_reports"`
	PendingRequestsRaised int    `json:"pending_requests_raised"`
	RequestsWaitingOnThem int    `json:"requests_waiting_on_them"`
	AutoCandidates        int    `json:"auto_candidates"`
}

// AssignUserRoleRequest — POST /api/v1/users/{userId}/roles.
type AssignUserRoleRequest struct {
	RoleID string `json:"role_id"`
}

// ReplaceUserPermissionOverridesRequest — PATCH .../permission-overrides.
// Atomic replace of both overlays; empty arrays clear them. Names must be
// in [permission.IdentityPermissions]; unknown → 422. OverridesVersion is the
// overrides_version GET /users/{userId} returned with the overrides the form
// was opened on: required, and the save answers 409 overrides_changed when the
// member's live overrides no longer have it.
type ReplaceUserPermissionOverridesRequest struct {
	Granted          []string `json:"granted"`
	Revoked          []string `json:"revoked"`
	OverridesVersion string   `json:"overrides_version"`
}

// AssignUserManagerRequest — PUT /api/v1/users/{userId}/manager.
// ManagerID must be a same-tenant Membership (composite FK enforces it;
// cross-tenant → 422).
type AssignUserManagerRequest struct {
	ManagerID string `json:"manager_id"`
	// Reason is optional (up to 500 characters) and is kept with the reporting-line history.
	Reason string `json:"reason,omitzero"`
}

// ReportingChangeDto is one row of GET /api/v1/users/{userId}/reporting-history (ADR 0076 L12).
// previous_manager_id is absent when the member had no manager, manager_id when the change cleared
// it. changed_by is the member of this company who made the change; by_support is true (and
// changed_by absent) when LeadKart support made it: the company never learns which operator.
type ReportingChangeDto struct {
	ID                string    `json:"id"`
	PreviousManagerID string    `json:"previous_manager_id,omitzero"`
	ManagerID         string    `json:"manager_id,omitzero"`
	ChangedBy         string    `json:"changed_by,omitzero"`
	BySupport         bool      `json:"by_support"`
	Reason            string    `json:"reason,omitzero"`
	BatchID           string    `json:"batch_id,omitzero"`
	ChangedAt         time.Time `json:"changed_at"`
}

// ListReportingHistoryResponse — 200 of GET /api/v1/users/{userId}/reporting-history, newest first.
type ListReportingHistoryResponse struct {
	Changes    []ReportingChangeDto `json:"changes"`
	HasMore    bool                 `json:"has_more"`
	NextCursor string               `json:"next_cursor,omitzero"`
}

// TransferReportsRequest — POST /api/v1/users/{userId}/reports/transfer (ADR 0076 L8).
// ManagerID is the member the direct reports of {userId} move under; empty means the
// leaver's effective manager (the nearest active member above them, else the Company
// Owner). Reason is required.
type TransferReportsRequest struct {
	ManagerID string `json:"manager_id"`
	Reason    string `json:"reason"`
}

// SkippedReportDto is a direct report that did not move: manager_not_eligible,
// insufficient_rank or forbidden.
type SkippedReportDto struct {
	UserID string `json:"user_id"`
	Code   string `json:"code"`
}

// TransferReportsResponse — 200 of the reports transfer: who moved and who did not. A
// skipped report is not an error; the others moved.
type TransferReportsResponse struct {
	Moved   []string           `json:"moved"`
	Skipped []SkippedReportDto `json:"skipped"`
}

// CreateUserRequest — POST /api/v1/users. Find-or-create-by-email
// (Auth0/Entra): the server attaches to an existing global Person or
// creates one.
type CreateUserRequest struct {
	Email     string `json:"email"`
	Password  string `json:"password"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	// ManagerID is the optional member the new user reports to, decided by the same rules as
	// PUT /users/{userId}/manager (ADR 0076 4.1). Refused as a whole: nobody is created.
	ManagerID string `json:"manager_id,omitzero"`
	// ManagerReason is the optional why (up to 500 characters), kept with the first history row.
	ManagerReason string `json:"manager_reason,omitzero"`
	// Mobile is the member's optional mobile (an Indian mobile number; stored in E.164).
	Mobile string `json:"mobile,omitzero"`
}

// CreateUserResponse — POST /api/v1/users 201 body: the new user exactly as GET /users/{id}
// returns it to this caller (ADR 0074: a mutation answers the resource); a creator who may not
// read users gets 201 with only {"id"}. The member signs in to the company with the typed
// password, whoever the person is (ADR 0079 amendment).
type CreateUserResponse struct {
	UserDto
}

// ----- Platform: cross-tenant Person + tenant ops ----------------------------

// PersonDto is a Person for Platform read endpoints. Password hash +
// security stamp are NEVER exposed.
type PersonDto struct {
	ID                     string    `json:"id"`
	Email                  string    `json:"email"`
	FirstName              string    `json:"first_name"`
	LastName               string    `json:"last_name"`
	IsActive               bool      `json:"is_active"`
	IsGloballySuspended    bool      `json:"is_globally_suspended"`
	GlobalSuspensionReason string    `json:"global_suspension_reason,omitzero"`
	GloballySuspendedAt    time.Time `json:"globally_suspended_at,omitzero"`
	CreatedAt              time.Time `json:"created_at"`
	// MfaEnrolled is whether the person holds a confirmed second factor (the platform person reads
	// and every person write's answer).
	MfaEnrolled bool `json:"mfa_enrolled"`
}

// GlobalSuspendPersonRequest — POST /api/v1/platform/persons/{personId}/global-suspend.
// Reason MUST be non-empty per data-retention.md audit canon.
type GlobalSuspendPersonRequest struct {
	Reason string `json:"reason"`
}

// UpdatePersonProfileRequest — PATCH /api/v1/platform/persons/{personId}/profile.
// Updates the GLOBAL Person profile, distinct from the per-Tenant fields
// in [UpdateUserProfileRequest].
type UpdatePersonProfileRequest struct {
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

// ListPersonMembershipsResponse — GET /api/v1/platform/persons/{personId}/memberships.
// Cross-tenant view of every Membership the Person holds.
type ListPersonMembershipsResponse struct {
	Memberships []UserDto `json:"memberships"`
	HasMore     bool      `json:"has_more"`
}

// ListAllTenantsResponse — GET /api/v1/platform/tenants.
// Cross-tenant operator dashboard listing.
type ListAllTenantsResponse struct {
	Tenants []TenantDto `json:"tenants"`
	// HasMore / NextCursor are the keyset envelope of the page (ADR 0038, C3-3).
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor,omitzero"`
	// StatusCounts are the whole platform's per status, whatever the filter is; first page only.
	StatusCounts *TenantStatusCountsDto `json:"status_counts,omitzero"`
}

// TenantStatusCountsDto is the number of companies per status (the chips of the operator's list).
type TenantStatusCountsDto struct {
	Active    int64 `json:"active"`
	Suspended int64 `json:"suspended"`
	Pending   int64 `json:"pending"`
}

// ListTenantsResponse — GET /api/v1/tenants?slug=acme. Canonical slug
// lookup per ADR 0052: 0-1 matches (Stripe/Auth0), not 404.
// Enumeration-safe (ADR 0044) — empty Tenants[] is "no such slug" OR
// "you can't see it", indistinguishable by design.
type ListTenantsResponse struct {
	Tenants []TenantDto `json:"tenants"`
	HasMore bool        `json:"has_more"`
}

// ----- Platform: Impersonation sessions --------------------------------------

// CreateImpersonationSessionRequest — POST /api/v1/platform/impersonation/sessions.
// Reason ≥10 chars; DurationMinutes optional (default 30, max 240).
type CreateImpersonationSessionRequest struct {
	TargetTenantID  string `json:"target_tenant_id"`
	Reason          string `json:"reason"`
	DurationMinutes int    `json:"duration_minutes,omitzero"`
}

// CreateImpersonationSessionResponse — 201 body per ADR 0045: scoped
// access token + expiry, used for the session lifetime. No refresh path
// (AWS STS AssumeRole canon); re-open to extend. Token aud is
// leadkart-impersonation; non-accepting routes reject it server-side.
type CreateImpersonationSessionResponse struct {
	SessionID               string    `json:"session_id"`
	TenantDisplayName       string    `json:"tenant_display_name"`
	ExpiresAtUTC            time.Time `json:"expires_at_utc"`
	AccessToken             string    `json:"access_token"`
	AccessTokenExpiresAtUTC time.Time `json:"access_token_expires_at_utc"`
	TokenType               string    `json:"token_type"` // always "Bearer"
}

// ImpersonationSessionDto is one entry in the GET response.
type ImpersonationSessionDto struct {
	SessionID      string `json:"session_id"`
	OperatorID     string `json:"operator_id"`
	TargetTenantID string `json:"target_tenant_id"`
	// TenantDisplayName is the target tenant's current display name (read at
	// response time, so a rename shows on the next read).
	TenantDisplayName string    `json:"tenant_display_name"`
	Reason            string    `json:"reason"`
	CreatedAt         time.Time `json:"created_at"`
	ExpiresAt         time.Time `json:"expires_at"`
	// ExpiresInSeconds is what is left by the server's clock, so a client with a
	// wrong or sleeping clock need not compare ExpiresAt with its own.
	ExpiresInSeconds int64 `json:"expires_in_seconds"`
}

// ListImpersonationSessionsResponse — GET .../impersonation/sessions.
type ListImpersonationSessionsResponse struct {
	Sessions []ImpersonationSessionDto `json:"sessions"`
	HasMore  bool                      `json:"has_more"`
}

// ----- Platform: Stats -------------------------------------------------------

// PlatformStatsResponse — GET /api/v1/platform/stats. Operator dashboard
// counts. Deltas is populated only on ?delta_window=24h|7d|30d (closed
// set per ADR 0040) and counts "new rows since now() - window" per base
// metric. Cached 5min keyed by delta_window.
type PlatformStatsResponse struct {
	TenantsTotal               int                  `json:"tenants_total"`
	TenantsActive              int                  `json:"tenants_active"`
	TenantsSuspended           int                  `json:"tenants_suspended"`
	PersonsTotal               int                  `json:"persons_total"`
	MembershipsActive          int                  `json:"memberships_active"`
	EmailChangeRequestsPending int                  `json:"email_change_requests_pending"` // the pending requests only staff decide: the staff queue's ?approver=platform (ADR 0078)
	Deltas                     *PlatformStatsDeltas `json:"deltas,omitzero"`
}

// PlatformStatsDeltas carries "Δ in the last <window>". Same metric
// names as the base counts for uniform "<base> (+<delta>)" rendering.
type PlatformStatsDeltas struct {
	Window            string `json:"window"` // "24h" | "7d" | "30d"
	TenantsTotal      int    `json:"tenants_total"`
	TenantsActive     int    `json:"tenants_active"`
	PersonsTotal      int    `json:"persons_total"`
	MembershipsActive int    `json:"memberships_active"`
}

// ----- Role management -------------------------------------------------------

// RoleDto is a [role.Role] for read endpoints. ParentRoleID (ADR 0054)
// is empty for a root role; drives the hierarchy tree + inheritance
// preview.
type RoleDto struct {
	ID              string    `json:"id"`
	TenantID        string    `json:"tenant_id"`
	Name            string    `json:"name"`
	IsSystemDefault bool      `json:"is_system_default"`
	IsSuperAdmin    bool      `json:"is_super_admin"`
	HierarchyLevel  int       `json:"hierarchy_level"`
	Permissions     []string  `json:"permissions"`
	CreatedAt       time.Time `json:"created_at"`
	ParentRoleID    string    `json:"parent_role_id,omitzero"`
	// IsActive is false for an inactive role: it confers nothing, takes no new holder and cannot
	// be edited until it is reactivated (ADR 0073). A role is never deleted.
	IsActive bool `json:"is_active"`
	// MemberCount is how many ACTIVE members hold the role (C4-1). Absent when the caller lacks
	// identity.users.view, the rule the roster read has; 0 is a real answer, so it is a pointer.
	MemberCount *int `json:"member_count,omitzero"`
}

// ListRolesResponse — GET /api/v1/roles. ?status=active|inactive|all (default active).
type ListRolesResponse struct {
	Roles   []RoleDto `json:"roles"`
	HasMore bool      `json:"has_more"`
	// StatusCounts is the company's roles per status, whatever ?status= is (the list is not
	// paginated, so it is always present).
	StatusCounts *lifecycle.Counts `json:"status_counts,omitzero"`
}

// CreateRoleRequest — POST /api/v1/roles. name and hierarchy_level are
// REQUIRED (decodeFullBody: an omitted level would otherwise be stored as 0);
// HierarchyLevel in [1, 99]. IsSuperAdmin is absent on
// purpose (seed-only; see CreateRoleCommand). ParentRoleID (ADR 0054)
// optional — omit/empty/null = root; same-tenant only, DB enforces
// cross-tenant + cycle prevention.
type CreateRoleRequest struct {
	Name           string `json:"name"`
	HierarchyLevel int    `json:"hierarchy_level"`
	ParentRoleID   string `json:"parent_role_id,omitzero" optional:"true"`
}

// UpdateRoleRequest — PATCH /api/v1/roles/{roleId}. Both optional: empty
// Name skips rename, nil HierarchyLevel skips re-level (pointer over -1
// sentinel).
type UpdateRoleRequest struct {
	Name           string `json:"name,omitzero"`
	HierarchyLevel *int   `json:"hierarchy_level,omitzero"`
}

// ReplaceRolePermissionsRequest — PUT /api/v1/roles/{roleId}/permissions.
type ReplaceRolePermissionsRequest struct {
	Permissions []string `json:"permissions"`
}

// RolePermissionRequest — POST /api/v1/roles/{roleId}/permissions/{grant,revoke}.
type RolePermissionRequest struct {
	Permission string `json:"permission"`
}

// SetRoleParentRequest — PATCH /api/v1/roles/{roleId}/parent (ADR 0058).
// The parent_role_id KEY is required; an explicit JSON null (or empty) clears
// the parent (soft-deletes the active edge → root), a missing key is 400. Non-empty must be a same-tenant role UUID; DB
// rejects cross-tenant + cycle. reason is optional audit text, 10-1024
// chars when set.
type SetRoleParentRequest struct {
	ParentRoleID *string `json:"parent_role_id" nullable:"true"`
	Reason       string  `json:"reason,omitzero" optional:"true"`
}

// ----- Tenant management -----------------------------------------------------

// TenantDto is a Tenant for read endpoints — full profile, statutory,
// contact, settings, display prefs, lifecycle timestamps. Mirrors the
// .NET TenantDto.
type TenantDto struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	LegalName   string `json:"legal_name"`
	DisplayName string `json:"display_name"`
	// admin_email removed in migration 20260507000008 — now derived
	// (CompanyOwner membership → person.email). Use /v1/users instead.
	Status         string            `json:"status"`
	CreatedAt      time.Time         `json:"created_at"`
	ActivatedAt    time.Time         `json:"activated_at,omitzero"`
	SuspendedAt    time.Time         `json:"suspended_at,omitzero"`
	GSTNumber      string            `json:"gst_number,omitzero"`
	PANNumber      string            `json:"pan_number,omitzero"`
	AdminPhone     string            `json:"admin_phone,omitzero"`
	AdminAddress   AdminAddressDto   `json:"admin_address"`
	PasswordPolicy PasswordPolicyDto `json:"password_policy"`
	Locale         string            `json:"locale,omitzero"`
	TimeZone       string            `json:"time_zone,omitzero"`
	DateFormat     string            `json:"date_format,omitzero"`
	Currency       string            `json:"currency,omitzero"`
	// Version counts the section edits that changed the company (C5-1; 0 when never edited): send it
	// back as expected_version on a section PATCH.
	Version int64 `json:"version"`

	// MissingFields is the company's gaps, each naming what it blocks (always an array); Incomplete
	// is len > 0.
	MissingFields []completeness.Gap `json:"missing_fields"`
	Incomplete    bool               `json:"incomplete"`
}

// AdminAddressDto is the postal-address slice of [TenantDto].
type AdminAddressDto struct {
	Street    string `json:"street,omitzero"`
	City      string `json:"city,omitzero"`
	District  string `json:"district,omitzero"`
	State     string `json:"state,omitzero"`
	StateCode string `json:"state_code,omitzero"`
	Pincode   string `json:"pincode,omitzero"`
}

// PasswordPolicyDto is the password-policy slice of [TenantDto].
type PasswordPolicyDto struct {
	MinLength         int  `json:"min_length"`
	RequireUppercase  bool `json:"require_uppercase"`
	RequireLowercase  bool `json:"require_lowercase"`
	RequireDigit      bool `json:"require_digit"`
	RequireSymbol     bool `json:"require_symbol"`
	MaxFailedAttempts int  `json:"max_failed_attempts"`
	LockoutMinutes    int  `json:"lockout_minutes"`
}

// UpdateTenantProfileRequest — PATCH /api/v1/tenants/{tenantId}/profile.
type UpdateTenantProfileRequest struct {
	LegalName   string `json:"legal_name"`
	DisplayName string `json:"display_name"`
	// ExpectedVersion is the TenantDto.version the form was loaded at (C5-1, optional on all five
	// section PATCHes): a stale one is 409 tenant_version_conflict and nothing changes; absent keeps
	// last-write-wins.
	ExpectedVersion *int64 `json:"expected_version" optional:"true"`
}

// UpdateTenantStatutoryRequest — PATCH /api/v1/tenants/{tenantId}/statutory.
// Empty strings clear a declaration; a zero [tenant.Statutory] is valid
// for not-yet-onboarded tenants.
type UpdateTenantStatutoryRequest struct {
	GSTNumber       string `json:"gst_number"`
	PANNumber       string `json:"pan_number"`
	ExpectedVersion *int64 `json:"expected_version" optional:"true"`
}

// UpdateTenantAdminContactRequest — PATCH .../admin-contact.
type UpdateTenantAdminContactRequest struct {
	Phone           string          `json:"phone"`
	Address         AdminAddressDto `json:"address"`
	ExpectedVersion *int64          `json:"expected_version" optional:"true"`
}

// UpdateTenantSettingsRequest — PATCH .../settings.
type UpdateTenantSettingsRequest struct {
	PasswordPolicy  PasswordPolicyDto `json:"password_policy"`
	ExpectedVersion *int64            `json:"expected_version" optional:"true"`
}

// UpdateTenantDisplayPreferencesRequest — PATCH .../display-preferences.
type UpdateTenantDisplayPreferencesRequest struct {
	Locale     string `json:"locale"`
	TimeZone   string `json:"time_zone"`
	DateFormat string `json:"date_format"`
	Currency   string `json:"currency"`
	// ExpectedVersion: see UpdateTenantProfileRequest.
	ExpectedVersion *int64 `json:"expected_version" optional:"true"`
}

// SuspendTenantRequest — POST .../suspend. Reason required (data-retention.md audit).
type SuspendTenantRequest struct {
	Reason string `json:"reason"`
}

// ----- Sessions --------------------------------------------------------------

// SessionDto is one GET /api/v1/auth/sessions entry: device label +
// created + last-refreshed (Auth0/Okta/GitHub shape). Tokens/hashes
// NEVER exposed.
type SessionDto struct {
	FamilyID    string    `json:"family_id"`
	TenantID    string    `json:"tenant_id"`
	DeviceLabel string    `json:"device_label"`
	CreatedAt   time.Time `json:"created_at"`
	LastUsedAt  time.Time `json:"last_used_at"`
	// IsCurrent is true on the caller's own session (the one its access token was minted for).
	IsCurrent bool `json:"is_current"`
}

// ListSessionsResponse — GET /api/v1/auth/sessions.
type ListSessionsResponse struct {
	Sessions []SessionDto `json:"sessions"`
	HasMore  bool         `json:"has_more"`
}

// RevokeAllSessionsRequest — DELETE /api/v1/auth/sessions body. Optional.
// ExceptCurrent keeps the caller's session ("sign me out of OTHER
// devices"). Reason defaults to "user_revoked_all" server-side.
type RevokeAllSessionsRequest struct {
	ExceptCurrent bool   `json:"except_current,omitzero"`
	Reason        string `json:"reason,omitzero"`
}

// RevokeAllSessionsResponse — DELETE /api/v1/auth/sessions response.
type RevokeAllSessionsResponse struct {
	RevokedCount int `json:"revoked_count"`
}

// ----- Permission-elevation approval workflow (ADR 0055) --------------------

// CreatePermissionRequestRequest — POST /api/v1/permission-requests body.
// permission must be in [permission.IdentityPermissions] (unknown → 422);
// duration_days optional (0 = default 7-day window); reason ≥10 chars.
type CreatePermissionRequestRequest struct {
	Permission   string `json:"permission"`
	DurationDays int    `json:"duration_days,omitzero"`
	Reason       string `json:"reason"`
}

// CreatePermissionRequestResponse — POST /api/v1/permission-requests 201 body.
// ApproverMembershipID is the requester's current manager (empty when
// none — then only Platform operators can approve).
type CreatePermissionRequestResponse struct {
	RequestID            string `json:"request_id"`
	ApproverMembershipID string `json:"approver_membership_id,omitzero"`
	Status               string `json:"status"` // always "pending" on the 201 path
}

// ApprovePermissionRequestRequest — POST .../{id}/approve. decision_reason
// optional, max 1024 chars (DB CHECK).
type ApprovePermissionRequestRequest struct {
	DecisionReason string `json:"decision_reason,omitzero"`
}

// DenyPermissionRequestRequest — POST .../{id}/deny. decision_reason
// required (ADR 0055 audit).
type DenyPermissionRequestRequest struct {
	DecisionReason string `json:"decision_reason"`
}

// PermissionRequestDto is the read shape of a permission-elevation
// request. Wire-stable; ADR 0055 expands via new optional fields only.
type PermissionRequestDto struct {
	ID                    string    `json:"id"`
	TenantID              string    `json:"tenant_id"`
	RequesterMembershipID string    `json:"requester_membership_id"`
	Permission            string    `json:"permission"`
	DurationDays          int       `json:"duration_days"`
	Reason                string    `json:"reason"`
	State                 string    `json:"state"`
	ApproverMembershipID  string    `json:"approver_membership_id,omitzero"`
	DecidedAt             time.Time `json:"decided_at,omitzero"`
	DecisionReason        string    `json:"decision_reason,omitzero"`
	// CancelCause is requester_left when the requester's deactivation cancelled the request (ADR 0077).
	CancelCause string    `json:"cancel_cause,omitzero"`
	ExpiresAt   time.Time `json:"expires_at,omitzero"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// CanApprove is present on the approver queue (GET ...?role=approver) and on
	// one request's read: whether the caller may approve it as asked. Approve
	// succeeds iff can_approve is true.
	CanApprove *bool `json:"can_approve,omitzero" optional:"true"`
}

// ----- Admin-managed sign-in (ADR 0078) ----------------------------------------

// CreateEmailChangeRequestRequest — POST /email-change-requests: the caller's own request.
type CreateEmailChangeRequestRequest struct {
	NewEmail string `json:"new_email"`
	Reason   string `json:"reason"`
}

// DenyEmailChangeRequestRequest — POST .../deny: the reason the requester is told.
type DenyEmailChangeRequestRequest struct {
	DecisionReason string `json:"decision_reason"`
}

// ChangeUserEmailRequest — PUT /users/{userId}/email and /platform/persons/{personId}/email.
type ChangeUserEmailRequest struct {
	Email string `json:"email"`
}

// TemporaryPasswordResponse — the 201 of a password reset: shown once, never stored in
// clear, never logged. The person must replace it at the next sign-in.
type TemporaryPasswordResponse struct {
	TemporaryPassword  string `json:"temporary_password"`
	MustChangePassword bool   `json:"must_change_password"`
}

// PlatformResetPasswordRequest — the optional body of POST /platform/persons/{id}/password-resets
// (ADR 0079 amendment): the memberships whose login is reset; empty is every current one.
type PlatformResetPasswordRequest struct {
	MembershipIDs []string `json:"membership_ids,omitzero"`
}

// ReactivateUserResponse — the 201 of a reactivation (ADR 0079 and its amendment): the temporary
// password of the member's login in the company, shown once (the person must replace it at the
// next sign-in).
type ReactivateUserResponse struct {
	TemporaryPassword string `json:"temporary_password"`
}

// EmailChangeRequestDto — one email-change request. approver is company or platform (who
// decides); state pending, approved, denied or cancelled; cancel_cause withdrawn,
// superseded, requester_left or email_changed. A decision names the company decider
// (decided_by_membership_id) or says LeadKart staff decided (decided_by_staff).
type EmailChangeRequestDto struct {
	ID                    string    `json:"id"`
	TenantID              string    `json:"tenant_id"`
	RequesterMembershipID string    `json:"requester_membership_id"`
	PersonID              string    `json:"person_id"`
	CurrentEmail          string    `json:"current_email"`
	NewEmail              string    `json:"new_email"`
	Reason                string    `json:"reason"`
	Approver              string    `json:"approver"`
	State                 string    `json:"state"`
	DecidedByMembershipID string    `json:"decided_by_membership_id,omitzero"`
	DecidedByStaff        bool      `json:"decided_by_staff"`
	DecidedAt             time.Time `json:"decided_at,omitzero"`
	DecisionReason        string    `json:"decision_reason,omitzero"`
	CancelCause           string    `json:"cancel_cause,omitzero"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// ListEmailChangeRequestsResponse — paginated list (ADR 0038).
type ListEmailChangeRequestsResponse struct {
	Requests   []EmailChangeRequestDto `json:"requests"`
	HasMore    bool                    `json:"has_more"`
	NextCursor string                  `json:"next_cursor,omitzero"`
}

// ListPermissionRequestsResponse — paginated GET response. requests
// always non-nil; cursor semantics per ADR 0038.
type ListPermissionRequestsResponse struct {
	Requests   []PermissionRequestDto `json:"requests"`
	HasMore    bool                   `json:"has_more"`
	NextCursor string                 `json:"next_cursor,omitzero"`
	// Sort is the applied order: the approver queue's `created:asc` (default) or `created:desc`; the requester's history is `created:desc`.
	Sort string `json:"sort"`
}

// ----- Errors ----------------------------------------------------------------

// ErrorResponse is the shared 4xx/5xx body — RFC 9457 Problem Details
// plus LeadKart-legacy fields. The legacy error+message stay populated
// for clients branching on error; field-level errors go in the errors
// map (RFC 9457 §3.1 extension).
//
// Enumeration safety (ADR 0044): empty Message + nil Errors when the
// caller lacks access — the status code is the only signal, never
// existence info.
//
// Wire shape:
//
//	{
//	  "type":    "https://leadkart.api/errors/validation",   // RFC 9457 §3.1.1
//	  "title":   "Validation failed",                          // §3.1.2
//	  "status":  422,                                          // §3.1.3
//	  "detail":  "One or more fields are invalid",             // §3.1.4
//	  "error":   "validation_failed",                          // LeadKart legacy
//	  "message": "One or more fields are invalid",             // LeadKart legacy
//	  "errors": {                                              // RFC 9457 ext
//	    "email":    ["must be a valid email address"],
//	    "password": ["must be at least 8 characters", "must contain a digit"]
//	  }
//	}
type ErrorResponse struct {
	// RFC 9457 Problem Details fields.
	Type   string `json:"type,omitzero"`
	Title  string `json:"title,omitzero"`
	Status int    `json:"status,omitzero"`
	Detail string `json:"detail,omitzero"`

	// LeadKart legacy fields (kept for backward compat).
	Error   string `json:"error"`            // machine-parseable code
	Message string `json:"message,omitzero"` // human-readable

	// Reason refines Error where a client needs to react differently to one
	// failure of a code (RFC 9457 extension). Today only
	// 401 refresh_rejected carries one: "session_expired" (the session reached its
	// absolute lifetime or sat idle past the idle lifetime; sign in again) or
	// "tenant_suspended" (the company is suspended). Empty otherwise.
	Reason string `json:"reason,omitzero"`

	// AttemptsLeft is how many more wrong passwords a sign-in may try before the
	// account pauses (web contract A-3). Only 401 invalid_credentials carries it, and
	// it carries it for every address (a real account, one with no account, a malformed
	// one) with the same countdown, so it says nothing about whether an account exists.
	AttemptsLeft int `json:"attempts_left,omitzero"`

	// Field-level errors (RFC 9457 §3.1 extension; key = JSON field
	// name, value = list of error messages). Populated by validation
	// failures; nil for non-validation errors.
	Errors map[string][]string `json:"errors,omitzero"`

	// Holders is the number of members, active or not, that still hold the role (RFC 9457
	// extension; only 409 role_in_use carries it). HolderNames are up to five of their display names.
	Holders     *int     `json:"holders,omitzero"`
	HolderNames []string `json:"holder_names,omitzero"`

	// CurrentVersion is the version a company is at now (RFC 9457 extension; of this module's
	// answers only 409 tenant_version_conflict carries it, C5-1; companysettings' 409
	// settings_version_conflict carries the same member). A pointer so version 0 is still sent.
	CurrentVersion *int64 `json:"current_version,omitzero"`
}

// UserPermissionOverridesDto is a member's live permission overrides: the
// grants not yet expired and the revoked names. PATCH .../permission-overrides
// replaces both lists, so a client starts a save from this and re-sends what it
// does not mean to remove.
type UserPermissionOverridesDto struct {
	Granted []GrantedOverrideDto `json:"granted"`
	Revoked []string             `json:"revoked"`
}

// GrantedOverrideDto is one granted override. ExpiresAt is absent for a
// permanent grant. Re-sending a time-bound grant by name keeps its expiry; the
// request cannot extend it.
type GrantedOverrideDto struct {
	Name      string    `json:"name"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// SearchMembersResponse — GET /api/v1/users/search (the member picker). Always
// a non-nil list; each hit carries a display name and designation only.
type SearchMembersResponse struct {
	Members []MemberHitDto `json:"members"`
}

// MemberHitDto is one picker row: no email, no phone, no person id.
type MemberHitDto struct {
	MembershipID string `json:"membership_id"`
	DisplayName  string `json:"display_name"`
	Designation  string `json:"designation,omitzero"`
	// Status is active or inactive (switched off, still with the company); a member who left is never offered.
	Status string `json:"status"`
}

// MemberNamesResponse — GET /api/v1/users/names: the display names of the members asked for, in the
// order asked, each once. An unknown id, or one of another company, is absent. A member who has left
// is still named (status left): a name resolves for good (ADR 0076 V11).
type MemberNamesResponse struct {
	Names []MemberNameDto `json:"names"`
}

// MemberNameDto is a member's name for attribution: no email, no phone, no person id.
type MemberNameDto struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Status      string `json:"status"`
}

// UserStatusCountsDto is how many members the tenant has per status.
type UserStatusCountsDto struct {
	Active   int `json:"active"`
	Inactive int `json:"inactive"`
	Left     int `json:"left"`
}

// ----- Staff two-step sign-in (production lane Tasks 14 and 15) ----------------------------------

// MfaChallengeProblem is 403 mfa_required / mfa_enrolment_required: the challenge token the factor
// routes take, and when it expires.
type MfaChallengeProblem struct {
	httpanswer.Problem

	MfaToken  string    `json:"mfa_token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// MfaCodeInvalidProblem is mfa_code_invalid with the tries left before the sign-in pauses.
type MfaCodeInvalidProblem struct {
	httpanswer.Problem

	AttemptsLeft int `json:"attempts_left"`
}

// MfaTokenRequest — POST /api/v1/auth/login/mfa/enrolment.
type MfaTokenRequest struct {
	MfaToken string `json:"mfa_token"`
}

// MfaCodeRequest — POST /api/v1/auth/login/mfa and .../enrolment/confirmation: the challenge and a
// code (a TOTP code, six digits, or a recovery code xxxxx-xxxxx; Go tells them apart by format).
type MfaCodeRequest struct {
	MfaToken string `json:"mfa_token"`
	Code     string `json:"code"`
}

// MfaSecretResponse — a new factor's secret (base32) and its otpauth URI (the QR code).
type MfaSecretResponse struct {
	Secret     string `json:"secret"`
	OTPAuthURI string `json:"otpauth_uri"`
}

// CompanyChoiceDto is the company choice a confirmed enrolment continues to.
type CompanyChoiceDto struct {
	CompanyChoiceToken string             `json:"company_choice_token"`
	ExpiresAt          time.Time          `json:"expires_at"`
	Companies          []CompanyOptionDto `json:"companies"`
}

// MfaEnrolmentConfirmationResponse — 200 of POST /api/v1/auth/login/mfa/enrolment/confirmation:
// always the ten recovery codes, plus exactly one of session or company_choice.
type MfaEnrolmentConfirmationResponse struct {
	RecoveryCodes []string          `json:"recovery_codes"`
	Session       *LoginResponse    `json:"session,omitzero"`
	CompanyChoice *CompanyChoiceDto `json:"company_choice,omitzero"`
}

// MfaCodeOnlyRequest — the body of the signed-in code routes: POST /api/v1/auth/step-up and
// /auth/me/mfa/enrolment/confirmation.
type MfaCodeOnlyRequest struct {
	Code string `json:"code"`
}

// StepUpResponse — 200 of POST /api/v1/auth/step-up: the session's access token again, carrying
// step_up_at, expiring when the presented one did. No refresh token: the session is unchanged.
type StepUpResponse struct {
	AccessToken          string    `json:"access_token"`
	AccessTokenExpiresAt time.Time `json:"access_token_expires_at"`
	TokenType            string    `json:"token_type"`
}

// MeMfaResponse — GET /api/v1/auth/me/mfa.
type MeMfaResponse struct {
	Required          bool       `json:"required"`
	Enrolled          bool       `json:"enrolled"`
	ConfirmedAt       *time.Time `json:"confirmed_at"`
	RecoveryCodesLeft int        `json:"recovery_codes_left"`
}

// RecoveryCodesResponse — 200 of POST /auth/me/mfa/enrolment/confirmation and
// /auth/me/mfa/recovery-codes: the ten codes, shown once. No token (pre-flight F-B4).
type RecoveryCodesResponse struct {
	RecoveryCodes []string `json:"recovery_codes"`
}

// MfaResetRequest — POST /api/v1/platform/persons/{personId}/mfa-resets.
type MfaResetRequest struct {
	Reason string `json:"reason"`
}

// CapabilitiesMfaDto — the capabilities' second factor: whether the mode requires one of the
// caller, whether they hold one, and the session's last step-up (null: none).
type CapabilitiesMfaDto struct {
	Required bool       `json:"required"`
	Enrolled bool       `json:"enrolled"`
	StepUpAt *time.Time `json:"step_up_at"`
}

// DrugLicenceDto is one of a company's drug licences.
type DrugLicenceDto struct {
	ID               string   `json:"id"`
	Forms            []string `json:"forms"`
	Number           string   `json:"number"`
	IssuingStateCode string   `json:"issuing_state_code"`
	ValidFrom        string   `json:"valid_from"`
	ValidTo          string   `json:"valid_to,omitzero"`
	Active           bool     `json:"active"`
	Status           string   `json:"status"`
	Version          int64    `json:"version"`
}

// DrugLicenceListResponse is GET /api/v1/tenants/{tenantId}/drug-licences: at most
// [companylicence.MaxPerCompany] licences, so one page holds them all and has_more is false.
type DrugLicenceListResponse struct {
	Items   []DrugLicenceDto `json:"items"`
	HasMore bool             `json:"has_more"`
}

// CreatedDrugLicenceResponse answers the create of a drug licence.
type CreatedDrugLicenceResponse struct {
	ID string `json:"id"`
}

// AddDrugLicenceRequest is POST /api/v1/tenants/{tenantId}/drug-licences.
type AddDrugLicenceRequest struct {
	Forms            []string `json:"forms"`
	Number           string   `json:"number"`
	IssuingStateCode string   `json:"issuing_state_code"`
	ValidFrom        string   `json:"valid_from"`
	ValidTo          string   `json:"valid_to" optional:"true"`
}

// EditDrugLicenceRequest is PUT /api/v1/tenants/{tenantId}/drug-licences/{licenceId}.
type EditDrugLicenceRequest struct {
	Forms            []string `json:"forms"`
	Number           string   `json:"number"`
	IssuingStateCode string   `json:"issuing_state_code"`
	ValidFrom        string   `json:"valid_from"`
	ValidTo          string   `json:"valid_to" optional:"true"`
	ExpectedVersion  int64    `json:"expected_version"`
}

// SavedViewDto is one saved list view.
type SavedViewDto struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Visibility string `json:"visibility"`
	Mine       bool   `json:"mine"`
	IsDefault  bool   `json:"is_default"`
	// Payload is the view document as stored.
	Payload json.RawMessage `json:"payload"`
	// Alerts: the owner is told about new rows that match.
	Alerts                bool   `json:"alerts"`
	CreatedByMembershipID string `json:"created_by_membership_id"`
	UpdatedAt             string `json:"updated_at"`
}

// SavedViewListDto is the views a member may open one list with.
type SavedViewListDto struct {
	Items   []SavedViewDto `json:"items"`
	HasMore bool           `json:"has_more"`
}

// CreateSavedViewRequest saves a new view.
type CreateSavedViewRequest struct {
	ListKey    string          `json:"list_key"`
	Name       string          `json:"name"`
	Visibility string          `json:"visibility"`
	Payload    json.RawMessage `json:"payload"`
	Alerts     bool            `json:"alerts,omitzero" optional:"true"`
}

// SavedViewCreatedDto names the view a create saved.
type SavedViewCreatedDto struct {
	ID string `json:"id"`
}

// UpdateSavedViewRequest changes what it names; a key left out is left as it is.
type UpdateSavedViewRequest struct {
	Name       *string         `json:"name,omitzero"`
	Visibility *string         `json:"visibility,omitzero"`
	Payload    json.RawMessage `json:"payload,omitzero"`
	Alerts     *bool           `json:"alerts,omitzero"`
}

// SetDefaultSavedViewRequest chooses the view a list opens with; null clears the choice.
type SetDefaultSavedViewRequest struct {
	ListKey string  `json:"list_key"`
	ViewID  *string `json:"view_id" nullable:"true"`
}
