package ports

// HTTP error codes — wire-stable identifiers consumed by clients
// (Svelte SPA, mobile apps, third-party integrations). Renaming any
// constant below is a BREAKING CHANGE: bump the API version and run
// the rename through expand-contract.
//
// Per `coding-standards.md` "No magic strings — production AND tests":
// every error code emitted by this package is declared here once and
// referenced by name everywhere else.
//
// Convention: snake_case strings, lowercase. Stripe + GitHub + AWS
// API responses converged on this shape pre-2020.
const (
	// ErrCodeInvalidBody — POST/PUT/PATCH body fails JSON decode.
	ErrCodeInvalidBody = "invalid_body"

	// ErrCodeInvalidQuery — required query parameter missing or
	// malformed (e.g. `?slug=` missing on GET /v1/tenants).
	ErrCodeInvalidQuery = "invalid_query"

	// ErrCodeInvalidSlug — slug VO factory rejected the input
	// (length / charset / reserved-name fail).
	ErrCodeInvalidSlug = "invalid_slug"

	// ErrCodeInvalidEmail — email VO factory rejected the input.
	ErrCodeInvalidEmail = "invalid_email"

	// ErrCodeInvalidCredentials — login wrong-password / unknown-
	// email / deleted-tenant / no-active-membership all collapse
	// to this code per `security.md` "Login flow — enumeration safety".
	// NEVER differentiate the cause in the response body. (A SUSPENDED tenant is
	// the one exception, [ErrCodeTenantSuspended], and only after the password was
	// verified.)
	ErrCodeInvalidCredentials = "invalid_credentials" //nolint:gosec // G101: error code, not a credential
	// ErrCodeCaptchaRequired — this deployment asks sign-in for a captcha and none was sent.
	ErrCodeCaptchaRequired = "captcha_required"
	// ErrCodeCaptchaInvalid — the captcha is wrong, expired or already used: solve a new one.
	ErrCodeCaptchaInvalid = "captcha_invalid"
	// ErrCodeCaptchaNotConfigured — no captcha key is set, so there is no challenge to solve.
	ErrCodeCaptchaNotConfigured = "captcha_not_configured"
	// ErrCodeAccountLocked — the attempt's counter hit the [person.MaxFailedLogins]
	// threshold + is inside the [person.LockoutDuration] cool-off. It speaks for the BROWSER,
	// not the person: a stranger's wrong guesses lock only browsers that never signed in (a known
	// browser, one holding a valid X-Device-Token, counts on its own row; ADR 0079 amendment), so a
	// client says "new browsers are paused", never "your account is locked". Per
	// NIST 800-63B §5.2.2 + ADR 0053. 423 Locked surface (RFC 4918
	// §11.3); Retry-After header carries seconds-until-unlock. Distinct
	// from invalid_credentials per OWASP Authentication Cheat Sheet
	// 2025 §7.7 — UX needs "wait + retry", not "try a different
	// password". Enumeration-safe (existence already revealed upstream
	// by the unknown-email path's collapse to invalid_credentials).
	ErrCodeAccountLocked = "account_locked"

	// ErrCodeRefreshRejected — refresh-token rotation refused
	// (consumed / expired / family revoked / reuse detected). Per
	// RFC 9700 §4.13: never disclose which arm failed — could leak
	// reuse-detection signal to attacker holding stolen token.
	ErrCodeRefreshRejected = "refresh_rejected"

	// RefreshReasonSessionExpired is the `reason` of a refresh_rejected answer for
	// a session that ended by time: it reached its absolute lifetime
	// (Refresh.AbsoluteTTL from the login) or sat idle for longer than
	// Refresh.SlidingTTL. The web shows "your session ended, sign in again".
	RefreshReasonSessionExpired = "session_expired"

	// RefreshReasonSessionReplaced is the `reason` of a refresh_rejected answer for a
	// session that a sign-in on another device ended (one device at a time, owner
	// decision 2026-11-29). The same code authn answers on any authenticated route for
	// an access token of that session (401 `session_replaced`). The web clears the
	// session and says "You were signed out because you signed in on another device".
	// Only given for a refresh token the caller already holds.
	RefreshReasonSessionReplaced = "session_replaced"

	// RefreshReasonTenantSuspended is the `reason` of a refresh_rejected answer for a
	// session of a suspended company: its members hold no session until the tenant is
	// reactivated (and then sign in again). It is only given for a refresh token the
	// caller already holds, so it reveals nothing about anyone else.
	RefreshReasonTenantSuspended = "tenant_suspended"

	// RefreshReasonTenantNotActive is the `reason` of a refresh_rejected answer for a
	// session of a company that is not active for any reason other than suspension: it
	// is pending (owner ruling 2026-11-21: "If a Company is not
	// Active no one can login from that org."). The family is revoked as
	// `tenant_not_active`; its members sign in again once the company is active. Only given for a refresh token the caller already holds.
	RefreshReasonTenantNotActive = "tenant_not_active"

	// RefreshReasonTemporaryPasswordExpired is the `reason` of a refresh_rejected answer for a
	// must-change session whose temporary password reached its lifetime (re-review 2 RR2-M7):
	// the session cannot outlive the password it signed in with; the family is revoked as
	// `temporary_password_expired`. The web says the temporary password expired and the admin
	// issues a new one. Only given for a refresh token the caller already holds.
	RefreshReasonTemporaryPasswordExpired = "temporary_password_expired"

	// ErrCodeTenantSuspended — login with the CORRECT password for a member of a
	// suspended company (403). It is only ever answered after the password was
	// verified, so a wrong password or an unknown email still answers
	// invalid_credentials and the code names nothing to someone who does not know the
	// password. The web shows "your company's account is suspended; contact support".
	ErrCodeTenantSuspended = "tenant_suspended"

	// ErrCodeTenantNotActive — login with the CORRECT password for a member of a
	// company that is pending (403). Answered only after the
	// password was verified, exactly like [ErrCodeTenantSuspended]. The web shows "your company is not active; contact
	// support".
	ErrCodeTenantNotActive = "tenant_not_active"

	// ErrCodeAccountSuspended — login with the CORRECT password of a person who is
	// deactivated or globally suspended (403). Answered only after the password was
	// verified, exactly like [ErrCodeTenantSuspended], so a wrong password or an
	// unknown email still answers invalid_credentials. The web shows "your sign-in has
	// been turned off; ask your company's admin".
	ErrCodeAccountSuspended = "account_suspended"

	// ErrCodeMembershipSwitchedOff — login with the CORRECT password of a person
	// Active in no company and switched off in one (403, review M7). Answered only
	// after the password was verified, like [ErrCodeAccountSuspended]; the attempt
	// does not count toward the lockout. The web says "your company has switched
	// off your sign-in; ask its admin".
	ErrCodeMembershipSwitchedOff = "membership_switched_off"

	// ErrCodeCompanyChoiceRequired — login with the CORRECT password of a person who may
	// sign in to more than one company (ADR 0079, Auth0's mfa_required shape): 403 with
	// the extensions company_choice_token, expires_at and companies; no session yet. The
	// web asks which company and posts the choice to /auth/login/company. Answered only
	// after the password was verified.
	ErrCodeCompanyChoiceRequired = "company_choice_required"

	// ErrCodeCompanyChoiceExpired — a company-choice token that is malformed, expired or
	// stale (the person's credential changed since the password was proved, or the
	// membership chosen is no longer Active): 401, sign in again (ADR 0079).
	//nolint:gosec // G101: error code, not a credential
	ErrCodeCompanyChoiceExpired = "company_choice_expired"

	// Staff two-step sign-in (production lane Tasks 14 and 15, ADR staff-two-step).
	//
	// ErrCodeMfaRequired — a right password of a person who must give a second factor: 403 with
	// mfa_token and expires_at; no session yet. Answered only after the password verified.
	ErrCodeMfaRequired = "mfa_required"
	// ErrCodeMfaEnrolmentRequired — the same, for a staff member with no factor in the required
	// mode: enrol one through /auth/login/mfa/enrolment first.
	ErrCodeMfaEnrolmentRequired = "mfa_enrolment_required"
	// ErrCodeMfaCodeInvalid — a wrong code, counted toward the 10-try sign-in lockout, with
	// attempts_left: 401 on /auth/login/mfa* (no session exists), 403 with no WWW-Authenticate on
	// a signed-in route, so the BFF never refreshes and replays it (pre-flight F-S1).
	ErrCodeMfaCodeInvalid = "mfa_code_invalid"
	// ErrCodeMfaChallengeExpired — a challenge token that is malformed, expired, spent (five code
	// attempts) or stale: 401, sign in again.
	//nolint:gosec // G101: error code, not a credential
	ErrCodeMfaChallengeExpired = "mfa_challenge_expired"
	// ErrCodeMfaNotOffered — a second-factor action the person may not take: a step-up with no
	// factor, a self enrolment of a person who is not staff: 403.
	ErrCodeMfaNotOffered = "mfa_not_offered"
	// ErrCodeStepUpRequired — the step-up window lapsed (5 minutes to start impersonation, 8 hours
	// for a scoped request into another company, 5 minutes for self enrolment and new recovery
	// codes): 403; the web asks for a code in place (POST /auth/step-up) and retries.
	ErrCodeStepUpRequired = "step_up_required"
	// ErrCodeMfaNotEnrolled — 409 on an MFA reset of a person who holds no second factor.
	ErrCodeMfaNotEnrolled = "mfa_not_enrolled"

	// ErrCodeStaleToken — the access token's session or security stamp is no longer the
	// person's (a sign-in elsewhere, a sign-out, a credential change) when a company switch
	// re-reads them inside its session transaction: 401, the same code authn answers when its
	// own check sees it first. The BFF refreshes; the refresh names why the session ended.
	//nolint:gosec // G101: error code, not a credential
	ErrCodeStaleToken = "stale_token"

	// ErrCodeInternalError — generic 500 surface. Detail goes to
	// slog.ErrorContext server-side; HTTP body stays empty to avoid
	// leaking stack traces / SQL fragments to clients.
	ErrCodeInternalError = "internal_error"

	// ErrCodeServiceBusy - the process-wide bound on concurrent Argon2id work was
	// full for longer than the queue timeout (503 + Retry-After). Every login
	// branch answers it the same way, so it is no existence oracle.
	ErrCodeServiceBusy = "service_busy"

	// ErrCodeRateLimited - a per-person budget is spent (429 + Retry-After). The
	// same wire code the HTTP middleware's limiters use.
	ErrCodeRateLimited = "rate_limited"

	// ErrCodeIncorrectCurrentPassword — change-password verify-current
	// gate failed. 401 surface — same shape as login's invalid_credentials
	// per `security.md` "Password change" + Auth0/Okta canon: never
	// distinguish "wrong current password" from other auth failures.
	//nolint:gosec // G101: error code, not a credential
	ErrCodeIncorrectCurrentPassword = "incorrect_current_password"

	// ErrCodePasswordBreached — HIBP-style breach checker rejected the
	// new password. 422 surface; UI prompts user to choose another.
	//nolint:gosec // G101: error code, not a credential
	ErrCodePasswordBreached = "password_breached"

	// ErrCodePasswordPolicyViolation - the password does not satisfy the
	// tenant password policy (ADR 0068 D13). 422 surface with the failed rule
	// codes under the offending field of the `errors` map (min_length,
	// max_length, requires_uppercase, requires_lowercase, requires_digit,
	// requires_symbol); the web renders one message per code.
	//nolint:gosec // G101: error code, not a credential
	ErrCodePasswordPolicyViolation = "password_policy_violation"

	// ErrCodePasswordSameAsCurrent — change-password caller supplied
	// new == current. 422 surface. Per Auth0 + Okta canon: reject the
	// no-op rather than silently committing nothing.
	//nolint:gosec // G101: error code, not a credential
	ErrCodePasswordSameAsCurrent = "password_same_as_current"

	// ErrCodeInvalidPassword — generic password-shape rejection
	// (empty / too short / too long). Used by change-password when the
	// password is missing or fails domain-layer validation (an admin's
	// reset takes no password: it issues one). 400 surface.
	//nolint:gosec // G101: error code, not a credential
	ErrCodeInvalidPassword = "invalid_password"

	// ErrCodeSessionNotFound — DELETE /api/v1/auth/sessions/{familyId}
	// returned a not-found OR not-owned-by-caller. Same code per
	// `security.md` enumeration-safety: never tell the attacker which
	// arm matched. 404 surface.
	ErrCodeSessionNotFound = "session_not_found"

	// ErrCodeInvalidFamilyID — path parameter `{familyId}` failed
	// UUID parse. 400 surface.
	ErrCodeInvalidFamilyID = "invalid_family_id"

	// ErrCodeEmailTaken — an email change (a request, its approval or an
	// admin's direct edit) names an address another person signs in with.
	// 409 surface (ADR 0078: the asker is a signed-in member or an admin, and
	// a sign-up already tells whether an address is taken).
	ErrCodeEmailTaken = "email_taken"

	// ErrCodeEmailSame — the new email is the person's current one. 422 surface.
	ErrCodeEmailSame = "email_same"

	// ErrCodeEmailChangePending — the person already has a pending email-change
	// request in another company (one pending per person; a pending request in
	// the same company is superseded instead). 409.
	ErrCodeEmailChangePending = "email_change_pending"

	// ErrCodeUserInactive — the member is not active in the company, so the
	// company does not change their sign-in (ADR 0078). 409 surface.
	ErrCodeUserInactive = "user_inactive"

	// ErrCodeEmailChangeRequestNotFound — no such request, or the caller may
	// not see it (never told apart). 404 surface.
	ErrCodeEmailChangeRequestNotFound = "email_change_request_not_found"

	// ErrCodeInvalidEmailChangeRequestID — path parameter `{requestId}` failed
	// UUID parse. 400 surface.
	ErrCodeInvalidEmailChangeRequestID = "invalid_email_change_request_id"

	// ErrCodeEmailChangeRequestInvalid — a reason missing or too long. 422.
	ErrCodeEmailChangeRequestInvalid = "email_change_request_invalid"

	// ErrCodeEmailChangeRequestNotPending — the request was already approved,
	// denied or cancelled. 409 surface.
	ErrCodeEmailChangeRequestNotPending = "email_change_request_not_pending"

	// ErrCodeStaffEmail — the address belongs to LeadKart staff (a current
	// member of the platform tenant): no company adds it as a member or an
	// owner (owner decision 2026-12-08). 409 surface; an import row carries it
	// as errors.email ["staff_email"].
	ErrCodeStaffEmail = "staff_email"

	// ErrCodeStaffAuthorityRequired — the target is the company's owner or a
	// super-admin member: only LeadKart staff change their sign-in (ADR 0078,
	// review ACR-M9). 403 surface.
	ErrCodeStaffAuthorityRequired = "staff_authority_required"

	// ErrCodeTemporaryPasswordExpired — sign-in with the right password, but an
	// admin's temporary one whose lifetime is over; the admin resets it again
	// (ADR 0078, review ACR-C2). 403 surface, only after the password check.
	//nolint:gosec // G101: error code, not a credential
	ErrCodeTemporaryPasswordExpired = "temporary_password_expired"

	// ErrCodeTenantNotFound — tenant ID has no matching row. 404 surface.
	ErrCodeTenantNotFound = "tenant_not_found"

	// ErrCodeInvalidTenantID — path parameter `{tenantId}` failed UUID
	// parse. 400 surface.
	ErrCodeInvalidTenantID = "invalid_tenant_id"

	// ErrCodeTenantInvalid — aggregate-level invariant violation
	// (over-length name, terminal-state transition, etc.). 422 surface.
	ErrCodeTenantInvalid = "tenant_invalid"

	// ErrCodeTenantVersionConflict — a tenant section PATCH carried an expected_version that is no
	// longer the company's current version (409, C5-1); the body carries current_version.
	ErrCodeTenantVersionConflict = "tenant_version_conflict"
	msgTenantVersionConflict     = "the company was changed by someone else since you opened it: reload and apply your edit again"

	// ErrCodePlatformTenantUndeletable — the suspend command targeted a
	// tenant that holds an active SuperAdmin role-holder. 422 surface.
	// Operators must rotate SuperAdmins off the tenant first per migration
	// 20260507000008's guard. (The code keeps its name: the web matches it.)
	ErrCodePlatformTenantUndeletable = "platform_tenant_undeletable"

	// ErrCodeUserNotFound — membership ID has no row in caller's
	// tenant. 404 surface; collapses "wrong tenant" + "doesn't exist"
	// per security.md enumeration safety.
	ErrCodeUserNotFound = "user_not_found"

	// ErrCodeInvalidUserID — path parameter `{userId}` failed UUID parse.
	// 400 surface.
	ErrCodeInvalidUserID = "invalid_user_id"

	// ErrCodeUserInvalid — Membership aggregate-level invariant
	// violation (deactivate without reason, terminal-state transition,
	// etc.). 422 surface.
	ErrCodeUserInvalid = "user_invalid"

	// ErrCodeInvalidRoleID — path/body role_id failed UUID parse.
	// 400 surface.
	ErrCodeInvalidRoleID = "invalid_role_id"

	// ErrCodeInvalidManagerID — body manager_id failed UUID parse.
	// 400 surface.
	ErrCodeInvalidManagerID = "invalid_manager_id"

	// ErrCodeReasonRequired — the reports transfer needs a non-blank reason (ADR 0076 L8). 422, like every bulk transfer (W2).
	ErrCodeReasonRequired = "reason_required"

	// ErrCodeGrantExceedsAuthority — caller tried to confer a permission
	// (directly, via role permission edit, or via role assignment) they do
	// not hold (ADR 0068 D4). 403.
	ErrCodeGrantExceedsAuthority = "grant_exceeds_authority"

	// ErrCodeForbidden — a zero, cross-tenant or otherwise unauthorised
	// actor (authority.ErrNoAuthority). 403 surface.
	ErrCodeForbidden = "forbidden"

	// ErrCodeSelfModificationForbidden — the caller targeted their own
	// roles, permissions, status or manager (ADR 0068 D3). 403 surface.
	ErrCodeSelfModificationForbidden = "self_modification_forbidden"

	// ErrCodeInsufficientRank — the actor does not strictly outrank the
	// target member or role (ADR 0069 H2/H3). 403 surface.
	ErrCodeInsufficientRank = "insufficient_rank"

	// ErrCodeAdminTierRequired — identity.users.create (the only permission in
	// authority.AdminTierOnlyPermissions) was used, held, requested or conferred
	// below the Administrator tier. Owner ruling 2026-11-21. 403 surface.
	ErrCodeAdminTierRequired = "admin_tier_required"

	// ErrCodePersonMembershipsChanging — a person-level change (global suspend)
	// kept racing membership changes and was not applied; retry. 409 surface.
	ErrCodePersonMembershipsChanging = "person_memberships_changing"

	// ErrCodeWriteConflict — the change met a concurrent one in a database deadlock and was
	// rolled back whole (pg 40P01; ADR 0079 amendment fix round 1: two email moves crossing).
	// 409 surface, retryable: nothing was changed.
	ErrCodeWriteConflict = "write_conflict"

	// ErrCodeOwnershipAuthorityRequired — a cross-tenant operator under the
	// operator exemption tried to change who owns the tenant (assign or revoke
	// Company Owner, confer or remove tenant.admin, deactivate an owner) without
	// platform.tenants.ownership. 403 surface.
	ErrCodeOwnershipAuthorityRequired = "ownership_authority_required"

	// ErrCodeImpersonationNotAllowed — the action is refused during an
	// impersonation session (ADR 0069 H4). 403 surface.
	ErrCodeImpersonationNotAllowed = "impersonation_not_allowed"

	// ErrCodeLastOwnerProtected — the change would leave the tenant without
	// an active owner (ADR 0069 H6). 409 surface.
	ErrCodeLastOwnerProtected = "last_owner_protected"

	// ErrCodeOwnerProtected — tenant.admin cannot be revoked from an owner
	// (ADR 0069 H6). 409 surface.
	ErrCodeOwnerProtected = "owner_protected"

	// ErrCodeRoleSystemDefault — a system-default role cannot be changed
	// (ADR 0069 H6). 409 surface.
	ErrCodeRoleSystemDefault = "role_system_default"

	// ErrCodeRoleInUse — the role is still held by active members; the body's
	// errors.active_holders carries the count. 409.
	ErrCodeRoleInUse = "role_in_use"

	// ErrCodeRoleInactive - the role is inactive: it cannot be assigned, edited or made a parent
	// until it is reactivated (ADR 0073).
	ErrCodeRoleInactive = "role_inactive"

	// ErrCodeManagerNotEligible — the proposed manager is not a same-tenant
	// member still with the company (Active or Inactive, ADR 0079) more senior
	// than the subordinate, or the link would close a reporting cycle (ADR 0069
	// H4). 422 surface.
	ErrCodeManagerNotEligible = "manager_not_eligible"

	// ErrCodeAssigneeNotEligible — the member named to receive a leaver's work is not an active
	// member of the company other than the leaver (ADR 0077). 422 surface; nothing was written.
	ErrCodeAssigneeNotEligible = "assignee_not_eligible"

	// ErrCodeHandoverNotFound — a retry names a member who has no hand-over (ADR 0077). 404 surface.
	ErrCodeHandoverNotFound = "handover_not_found"

	// ErrCodeRoleLevelBreaksReporting — re-levelling a role would leave one of
	// its active holders not strictly junior to their manager, or a direct
	// report of a holder not strictly junior to the holder (ADR 0069 H3).
	// 422 surface.
	ErrCodeRoleLevelBreaksReporting = "role_level_breaks_reporting"

	// ErrCodeRoleParentNotEligible — the proposed parent role is not more
	// senior than its child (ADR 0069 H6). 422 surface.
	ErrCodeRoleParentNotEligible = "role_parent_not_eligible"

	// ErrCodeMemberRolesInconsistent — a membership's assigned roles cannot
	// all be loaded as its tenant's roles, so its rank cannot be decided.
	// 409 surface.
	ErrCodeMemberRolesInconsistent = "member_roles_inconsistent"

	// ErrCodeUserAlreadyActive — reactivating a member who is already active (re-review 2
	// RR2-C1: a reactivation issues a temporary password, so it is never a silent no-op).
	// 409 surface.
	ErrCodeUserAlreadyActive = "user_already_active"

	// ErrCodeMobileTaken — another current member of the company holds the mobile (lane OW): one
	// number names one member. 409 surface, with errors{mobile:[mobile_taken]}.
	ErrCodeMobileTaken = "mobile_taken"

	// ErrCodeUserLeft — switching off a member who has left (ADR 0079): the way back is
	// reactivation. 409 surface.
	ErrCodeUserLeft = "user_left"

	// ErrCodeUserNotLeft — reactivating a member who is switched off, not left (ADR 0079): the
	// way back is activation. Nothing is issued. 409 surface.
	ErrCodeUserNotLeft = "user_not_left"

	// ErrCodeUserAlreadyMember — adding a person who already has a membership in this company,
	// an inactive one (re-review 2 OOS-A): reactivate them instead. 409 surface.
	ErrCodeUserAlreadyMember = "user_already_member"

	// ErrCodeOverridesChanged — a replace-permission-overrides save carried an
	// overrides_version that is not the version of the member's live overrides:
	// a time-bound grant expired, a request was approved or someone else saved
	// after the form was opened. Nothing was changed; the client reads the user
	// again. 409 surface.
	ErrCodeOverridesChanged = "overrides_changed"

	// ErrCodePermissionUnknown — replace-permission-overrides request
	// carried a permission name not in [permission.IdentityPermissions].
	// 422 surface; offending name in message body.
	ErrCodePermissionUnknown = "permission_unknown"

	// ErrCodeRoleNotFound — role ID has no live row in caller's tenant.
	// 404 surface.
	ErrCodeRoleNotFound = "role_not_found"

	// ErrCodeRoleNameTaken — role create / rename collided with an
	// existing live role name in the tenant. 409 surface.
	ErrCodeRoleNameTaken = "role_name_taken"

	// ErrCodeRoleInvalid — Role aggregate-level invariant violation
	// (system-default mutation attempt, hierarchy out of range, etc.).
	// 422 surface.
	ErrCodeRoleInvalid = "role_invalid"

	// ErrCodeRoleHierarchyCycle — SetRoleParent / CreateRole rejected
	// because the proposed parent_role_id (or any of its ancestors) is
	// the role itself. 422 surface. ADR 0058 (Wave 9.4) — declarative
	// DB cycle trigger on identity.role_hierarchy_edges.
	ErrCodeRoleHierarchyCycle = "role_hierarchy_cycle"

	// ErrCodeRoleHierarchyCrossTenant — composite FK rejected an edge
	// whose child + parent live in different tenants. 422 surface.
	// ADR 0058 — declarative replacement for the Wave 9.1d SECURITY
	// DEFINER trigger.
	ErrCodeRoleHierarchyCrossTenant = "role_hierarchy_cross_tenant"

	// ErrCodeRoleHierarchySelfReference — child == parent. 400
	// surface; the aggregate guards + the DB CHECK chk_edge_no_self_loop
	// is the strict-gate fallback.
	ErrCodeRoleHierarchySelfReference = "role_hierarchy_self_reference"

	// ErrCodeRoleHierarchyEdgeExists — single-parent invariant
	// violated. 409 surface. ADR 0058 — partial unique index
	// uq_role_hierarchy_active_edge_per_child.
	ErrCodeRoleHierarchyEdgeExists = "role_hierarchy_edge_already_exists"

	// ErrCodeRoleHierarchyInvalidReason — supplied reason length
	// outside [10, 1024]. 422 surface. ADR 0058.
	ErrCodeRoleHierarchyInvalidReason = "role_hierarchy_invalid_reason"

	// ErrCodePersonNotFound — Person ID has no row globally. 404 surface.
	ErrCodePersonNotFound = "person_not_found"

	// ErrCodeInvalidPersonID — path parameter `{personId}` failed UUID parse.
	// 400 surface.
	ErrCodeInvalidPersonID = "invalid_person_id"

	// ErrCodePersonInvalid — Person aggregate-level invariant violation
	// (terminal-state transition, etc.).
	// 422 surface.
	ErrCodePersonInvalid = "person_invalid"

	// ErrCodeImpersonationInvalid — session-creation validation
	// rejection (reason too short, duration > 4h, etc.). 422 surface.
	ErrCodeImpersonationInvalid = "impersonation_invalid"

	// ErrCodeInvalidSessionID — `{sessionId}` path param failed UUID
	// parse. 400 surface. Distinct from session_not_found which the
	// session-revoke flow collapses into 204 idempotent no-op anyway.
	ErrCodeInvalidSessionID = "invalid_session_id"

	// ErrCodeInvalidDeltaWindow — ?delta_window= on GET /v1/platform/stats
	// wasn't in the closed set {24h, 7d, 30d}. 400 surface; closed-set
	// enforced to prevent cache-key explosion per ADR 0040.
	ErrCodeInvalidDeltaWindow = "invalid_delta_window"

	// ErrCodeInvalidCursor — paginated list endpoint received a cursor
	// that couldn't be base64-decoded or didn't carry valid JSON. 400
	// surface; clients should retry without the cursor (loads page 1).
	ErrCodeInvalidCursor = "invalid_cursor"

	// ErrCodeInvalidPageSize — page_size is not a positive integer (pagination.ParsePageSize).
	ErrCodeInvalidPageSize = "invalid_page_size"

	// ErrCodeInvalidFilter — a list filter (operator, tenant, from, to) failed to parse. 400.
	ErrCodeInvalidFilter = "invalid_filter"

	// ErrCodeSearchQueryTooShort — GET /v1/search ?q= was empty or
	// fewer than 2 characters after trim. 400 surface.
	ErrCodeSearchQueryTooShort = "search_query_too_short"

	// ErrCodeSearchQueryTooLong — GET /v1/users/search ?q= was over 100
	// characters after trim. 400 surface.
	ErrCodeSearchQueryTooLong = "search_query_too_long"

	// ErrCodeInvalidSearchPurpose — GET /v1/users/search ?for= is neither leads nor tasks. 400 surface.
	ErrCodeInvalidSearchPurpose = "invalid_search_purpose"

	// ErrCodeIDsRequired — GET /v1/users/names needs at least one id in ?ids=. 400 surface.
	ErrCodeIDsRequired = "ids_required"

	// ErrCodeTooManyIDs — GET /v1/users/names was asked for more than 100 ids. 400 surface.
	ErrCodeTooManyIDs = "too_many_ids"

	// ErrCodeInvalidIDs — an entry of GET /v1/users/names ?ids= is not a UUID. 400 surface.
	ErrCodeInvalidIDs = "invalid_ids"

	// ErrCodeInvalidStatusFilter — GET /v1/users ?status= is not one of
	// active, inactive, all. 400 surface.
	ErrCodeInvalidStatusFilter = "invalid_status_filter"

	// ErrCodeCurrentSessionUnknown — DELETE /v1/auth/sessions with
	// except_current:true from an access token that carries no session id.
	// 409; refresh the token and retry.
	ErrCodeCurrentSessionUnknown = "current_session_unknown"

	// ErrCodeInvalidSearchInclude — GET /v1/search ?include= cleared
	// all categories. 400 surface — at least one of persons|tenants
	// must be requested.
	ErrCodeInvalidSearchInclude = "invalid_search_include"

	// ErrCodeSearchCategoryForbidden — GET /v1/search ?include= names a
	// category (persons / tenants) the caller lacks the permission for.
	ErrCodeSearchCategoryForbidden = "search_category_forbidden"

	// ErrCodeAuditEventsRangeInvalid — audit-log read endpoints
	// received an invalid since/until range (since > until or
	// non-RFC-3339 timestamp). 400 surface.
	ErrCodeAuditEventsRangeInvalid = "audit_events_range_invalid"

	// ErrCodeValidationFailed — multi-field validation rejection
	// per RFC 9457 + ADR 0044. 422 surface; response body carries
	// the field-level errors map. Emitted by writeValidationError.
	ErrCodeValidationFailed = "validation_failed"

	ErrCodeDrugLicenceNotFound        = "drug_licence_not_found"
	ErrCodeDrugLicenceDuplicate       = "drug_licence_duplicate"
	ErrCodeDrugLicenceLimit           = "drug_licence_limit"
	ErrCodeDrugLicenceVersionConflict = "drug_licence_version_conflict"

	// Field codes: the values of the `errors{field: [code]}` map of a 422
	// validation_failed answer. Each is one snake_case token, never a sentence, so
	// a client translates or matches it. The value-object ones sit beside the
	// shared humantext codes (required, too_long, invalid_characters) and the
	// password rule codes.
	FieldCodeInvalidGSTIN = "invalid_gstin"
	FieldCodeInvalidPAN   = "invalid_pan"

	FieldCodeInvalidPhone = "invalid_phone"
	// FieldCodeInvalidAddress is the whole-address fallback under `address`; a
	// postal refusal names its part (`address.pincode`, ...) with postaladdress's
	// own codes (required, too_long, invalid_pincode, invalid_city).
	FieldCodeInvalidAddress = "invalid_address"
	// FieldCodeAlsoGranted is under `revoked`: a permission is listed in both
	// granted and revoked.
	FieldCodeAlsoGranted = "also_granted"
	// FieldCodeNotOffered is under `membership_id` of a company choice: the membership
	// was not one the company-choice token offered (ADR 0079).
	FieldCodeNotOffered = "not_offered"

	// FieldCodeLength — the text is shorter or longer than the field allows (an MFA reset reason:
	// 10 to 500 characters).
	FieldCodeLength = "length"
	// FieldCodeNotYours is under `membership_id` of a company switch: the membership is not
	// an Active one of the caller (another person's, one they left or were switched off
	// from, or none at all; ADR 0079).
	FieldCodeNotYours = "not_yours"
	// FieldCodeAlreadyCurrent is under `membership_id` of a company switch: the session is
	// already in that company (review T7 M5); nothing was spent or opened.
	FieldCodeAlreadyCurrent = "already_current"

	// ----- Permission-elevation approval workflow (ADR 0055) ---------------

	// ErrCodePermissionRequestNotFound — request ID has no row in the
	// caller's tenant. 404 surface; enumeration-safe per ADR 0044.
	ErrCodePermissionRequestNotFound = "permission_request_not_found"

	// ErrCodeInvalidPermissionRequestID — `{requestId}` path failed UUID
	// parse. 400 surface.
	ErrCodeInvalidPermissionRequestID = "invalid_permission_request_id"

	// ErrCodePermissionRequestInvalid — aggregate invariant violation
	// (short reason, out-of-bounds duration, malformed input). 422.
	ErrCodePermissionRequestInvalid = "permission_request_invalid"

	// ErrCodePermissionNotRequestable — the permission is not requestable
	// (tenant.admin, a platform-reserved name, or a name outside the
	// catalogue); on approve, a stored request names one. 422 surface.
	ErrCodePermissionNotRequestable = "permission_not_requestable"

	// ErrCodePermissionRequestPendingExists — at-most-one-pending
	// invariant rejected the submission. 409 Conflict.
	ErrCodePermissionRequestPendingExists = "permission_request_pending_exists"

	// ErrCodePermissionRequestNotPending — Approve/Deny/Cancel hit a
	// terminal-state request. 409 Conflict.
	ErrCodePermissionRequestNotPending = "permission_request_not_pending"

	// ErrCodePermissionRequestRequesterInactive - an approval found the
	// requester no longer able to receive the grant (deactivated, suspended,
	// or locked since the request was filed). 409; the request stays
	// pending and can be denied or cancelled.
	ErrCodePermissionRequestRequesterInactive = "permission_request_requester_inactive"

	// ErrCodePermissionRequestRoleQuery — list endpoint's ?role= query
	// param was outside the closed set {requester, approver}. 400 surface.
	ErrCodePermissionRequestRoleQuery = "permission_request_role_query"
)

// ----- Saved list views -------------------------------------------------------
const (
	// ErrCodeSavedViewNotFound: no live view the caller may act on.
	ErrCodeSavedViewNotFound = "view_not_found"
	// ErrCodeInvalidSavedViewID: a view id that is not a UUID.
	ErrCodeInvalidSavedViewID = "invalid_view_id"
	// ErrCodeUnknownList: the list key names no list views can be saved for.
	ErrCodeUnknownList = "unknown_list"
	// ErrCodeInvalidName: a view name that is blank, too long or holds refused characters.
	ErrCodeInvalidName = "invalid_name"
	// ErrCodeInvalidVisibility: visibility is neither private nor team.
	ErrCodeInvalidVisibility = "invalid_visibility"
	// ErrCodeInvalidPayload: the view document is refused.
	ErrCodeInvalidPayload = "invalid_payload"
	// ErrCodePayloadTooLarge: the view document is over its size limit.
	ErrCodePayloadTooLarge = "payload_too_large"
	// ErrCodeTooManyViews: the caller already holds the most views one list takes.
	ErrCodeTooManyViews = "too_many_views"
	// ErrCodeViewNameTaken: the caller already has a live view of the list by that name.
	ErrCodeViewNameTaken = "view_name_taken"
)

// Employee documents.
const (
	ErrCodeDocumentNotFound    = "document_not_found"
	ErrCodeFileNotFound        = "file_not_found"
	ErrCodeFileAlreadyAttached = "file_already_attached"
	ErrCodeTooManyDocuments    = "too_many_documents"
)
