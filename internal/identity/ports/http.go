package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// AddRoutes registers Identity HTTP handlers on mux. Mat Ryer 2024 canon:
// ports own request/response translation, not the routing scheme — the
// composition root chooses the URL space.
//
// verifier + stampValidator gate authenticated routes:
//   - verifier is the [authn.Verifier] used to validate the bearer JWT
//     (production wires *jwt.Issuer).
//   - stampValidator is the [authn.StampValidator] used to assert that
//     the JWT's security_stamp claim still matches the source-of-truth
//     stamp on the Person — i.e. the session has not been revoked
//     since the token was minted (per audit-checklist.md §12b cache
//     facade canon + security.md SecurityStamp rotation triggers).
//
// Both MUST be non-nil for the auth-route block to register; pass
// (nil, nil) ONLY in test fixtures that exercise the unauthenticated
// surface only (probe routes / login / refresh / logout / emailed-token
// flows).
//
// Routes registered here:
//
//	POST /api/v1/tenants                   platform operator (platform.tenants.create): register a new tenant + admin user
//	POST /api/v1/auth/login                exchange credentials for ⟨access, refresh⟩
//	POST /api/v1/auth/refresh              rotate refresh token + reissue access
//	POST /api/v1/auth/logout               revoke a refresh-token family
//	POST /api/v1/auth/change-password      authenticated; rotate own password
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	mux.Handle("POST /api/v1/auth/login", handleLogin(log, a))
	mux.Handle("POST /api/v1/auth/refresh", handleRefresh(log, a))
	mux.Handle("POST /api/v1/auth/logout", handleLogout(log, a))

	// Anonymous endpoints (no JWT required) — emailed-token flows.
	mux.Handle("POST /api/v1/auth/request-password-reset", handleRequestPasswordReset(log, a))
	mux.Handle("POST /api/v1/auth/reset-password", handleResetPassword(log, a))
	mux.Handle("POST /api/v1/auth/confirm-email-change", handleConfirmEmailChange(log, a))

	if verifier != nil && stampValidator != nil {
		// Every authenticated route runs RequireFreshStamp — JWT signature
		// + expiry + tenant_id binding + security_stamp freshness check.
		// A token whose underlying Person has rotated its stamp (via
		// password/email change, global suspend) fails
		// 401 stale_token within ~30s of the rotation, even before the
		// outbox-driven cascade subscriber has invalidated the cache.
		auth := authn.RequireFreshStamp(verifier, stampValidator)
		mux.Handle("POST /api/v1/auth/change-password", auth(handleChangePassword(log, a)))
		mux.Handle("POST /api/v1/auth/request-email-change", auth(handleRequestEmailChange(log, a)))
		mux.Handle("GET /api/v1/auth/sessions", auth(handleListSessions(log, a)))
		// /me/capabilities — frontend nav/tier/button-visibility driver.
		// JWT-resident fields only (sub-millisecond, no DB hit). Per
		// ADR 0036 + Phase 1.5 — the JWT carries the resolved permission
		// bundle; this endpoint is a thin projection so the frontend
		// stops base64-decoding tokens to drive UI logic.
		mux.Handle("GET /api/v1/auth/me/capabilities", auth(handleGetCapabilities(log, a)))
		// /me/preferences — the person's own look (per person, across companies). Self-service:
		// the token's subject is the only person it can reach, so it needs no permission.
		mux.Handle("GET /api/v1/auth/me/preferences", auth(handleGetPreferences(log, a)))
		mux.Handle("PUT /api/v1/auth/me/preferences", auth(handlePutPreferences(log, a)))
		mux.Handle("DELETE /api/v1/auth/sessions/{familyId}", auth(handleRevokeSession(log, a)))
		mux.Handle("DELETE /api/v1/auth/sessions", auth(handleRevokeAllSessions(log, a)))

		p := permission.IdentityPermissions
		// The two lookups return the tenant's full profile (statutory ids, admin
		// contact, password policy): identity.tenants.view (tenant.admin implies it
		// in its own tenant) or platform.tenants.view. The handlers keep the
		// enumeration-safe answers inside the gate.
		tenantLookup := authn.RequireAnyPermission(verifier, stampValidator, p.Tenants.View, p.Platform.TenantsView)

		// Tenant management — permission-gated in the PATH tenant per
		// authn.RequireTenantPermission (ADR 0068). A tenant Admin can
		// manage their own tenant; slug-anchored Platform operators
		// (via platform.* equivalents) and SuperUsers can manage any.
		// Canonical slug lookup — Stripe/Auth0 listing-with-filter shape
		// per ADR 0052 (Wave 9.1c). Returns {tenants: [0|1 match]}.
		// Enumeration-safe per ADR 0044 (no-access = empty list).
		mux.Handle("GET /api/v1/tenants",
			tenantLookup(handleListTenantsByFilter(log, a)))

		// Slug lookup (deprecated — superseded by GET /tenants?slug=).
		// Kept for v0.2 frontend-contract compatibility per ADR 0049
		// grandfather rule. Remove in v0.4+ once frontend migrates.
		// Enumeration-safe 404 inline authz per ADR 0044.
		mux.Handle("GET /api/v1/tenants/by-slug/{slug}",
			tenantLookup(handleGetTenantBySlug(log, a)))

		// Permission-gated per ADR 0036/0068: the permission must be
		// satisfied IN THE PATH TENANT (tenant.admin only in its own).
		tenantView := authn.RequireTenantPermission(verifier, stampValidator, "tenantId", p.Tenants.View)
		tenantUpdate := authn.RequireTenantPermission(verifier, stampValidator, "tenantId", p.Tenants.Update)
		tenantSettings := authn.RequireTenantPermission(verifier, stampValidator, "tenantId", p.Tenants.UpdateSettings)
		mux.Handle("GET /api/v1/tenants/{tenantId}",
			tenantView(handleGetTenant(log, a)))
		mux.Handle("PATCH /api/v1/tenants/{tenantId}/profile",
			tenantUpdate(handleUpdateTenantProfile(log, a)))
		mux.Handle("PATCH /api/v1/tenants/{tenantId}/statutory",
			tenantUpdate(handleUpdateTenantStatutory(log, a)))
		mux.Handle("PATCH /api/v1/tenants/{tenantId}/admin-contact",
			tenantUpdate(handleUpdateTenantAdminContact(log, a)))
		mux.Handle("PATCH /api/v1/tenants/{tenantId}/settings",
			tenantSettings(handleUpdateTenantSettings(log, a)))
		mux.Handle("PATCH /api/v1/tenants/{tenantId}/display-preferences",
			tenantUpdate(handleUpdateTenantDisplayPreferences(log, a)))

		// Lifecycle — Platform-only per multi-tenancy.md "SuperUser
		// god-mode" + identity.tenants.{suspend,activate,delete}
		// permissions. Tenants do NOT self-suspend / self-restore via
		// these routes; those flows go through Platform-tier APIs.
		// platform(perm...) = platform-tenant anchor AND every named permission:
		// platform-tenant membership alone authorises nothing.
		platform := authn.RequirePlatformGate(verifier, stampValidator)
		// Tenant lifecycle writes stay possible against a suspended tenant; a
		// conflicting X-Tenant-Id is 400 (path wins).
		lifecycle := authn.TenantScopeLifecycle("tenantId")

		// Tenant onboarding is operator-only (ADR 0053 "no public sign-up
		// surface"; BRD PlatformManager onboarding; ADR 0068 D6).
		mux.Handle("POST /api/v1/tenants",
			platform(p.Platform.TenantsCreate)(handleRegisterTenant(log, a)))
		mux.Handle("POST /api/v1/tenants/{tenantId}/suspend",
			lifecycle(platform(p.Tenants.Suspend)(handleSuspendTenant(log, a))))
		mux.Handle("POST /api/v1/tenants/{tenantId}/activate",
			lifecycle(platform(p.Tenants.Activate)(handleActivateTenant(log, a))))

		// User (Membership) management — permission-gated per ADR 0036/0068.
		// Self-assigned roles/overrides/status/manager (D3) are refused by the
		// authority policy inside each command (ADR 0069): one decision point.
		// The identity writes the operator scope tree performs under X-Tenant-Id.
		// Every other module's mutation is read-only under a foreign header.
		writable := authn.TenantScopeWritable
		usersView := authn.RequirePermission(verifier, stampValidator, p.Users.View)
		usersCreate := authn.RequirePermission(verifier, stampValidator, p.Users.Create)
		usersUpdate := authn.RequirePermission(verifier, stampValidator, p.Users.Update)
		usersDeactivate := authn.RequirePermission(verifier, stampValidator, p.Users.Deactivate)
		usersReactivate := authn.RequirePermission(verifier, stampValidator, p.Users.Reactivate)
		usersUpdatePermissions := authn.RequirePermission(verifier, stampValidator, p.Users.UpdatePermissions)
		rolesAssign := authn.RequirePermission(verifier, stampValidator, p.Roles.Assign)
		rolesRevoke := authn.RequirePermission(verifier, stampValidator, p.Roles.Revoke)
		userSelfOrView := authn.RequirePermissionOrSelf(verifier, stampValidator, "userId", p.Users.View)
		userSelfOrUpdate := authn.RequirePermissionOrSelf(verifier, stampValidator, "userId", p.Users.Update)
		mux.Handle("GET /api/v1/users", usersView(handleListUsers(log, a)))
		// The member picker of reassignment: readable by whoever may reassign leads OR tasks; the
		// handler then requires the permission of the purpose it was asked for (?for=leads, the
		// default, or ?for=tasks) and bounds the result to who the caller may assign THAT kind of
		// work to. A literal path beats the {userId} wildcard in the mux.
		anyAssign := authn.RequireAnyPermission(verifier, stampValidator, p.Crm.Leads.Assign, p.Tasks.WorkItems.Reassign)
		mux.Handle("GET /api/v1/users/search", anyAssign(handleSearchMembers(log, a)))
		// ADR 0076 V11: names for attribution (an actor stamp on a lead, a quotation, a history row),
		// inactive members included. Readable by a member who can read any record that carries a
		// stamp: that is exactly "anyone who can see the record". Nothing but id, display name and status.
		recordReader := authn.RequireAnyPermission(verifier, stampValidator,
			p.Users.View, p.Tenants.View, p.Crm.Leads.Read, p.Tasks.WorkItems.Read,
			p.Orders.Quotations.Read, p.Orders.Orders.Read, p.Dispatch.ConsignmentNotes.Read, p.Inventory.Stock.Read)
		mux.Handle("GET /api/v1/users/names", recordReader(handleMemberNames(log, a)))
		mux.Handle("GET /api/v1/users/{userId}", userSelfOrView(handleGetUser(log, a)))
		// ADR 0076 L12: every manager change of the member; the same gate as the member's own read.
		mux.Handle("GET /api/v1/users/{userId}/reporting-history", userSelfOrView(handleGetReportingHistory(log, a)))
		mux.Handle("PATCH /api/v1/users/{userId}/profile",
			writable(userSelfOrUpdate(handleUpdateUserProfile(log, a))))
		mux.Handle("POST /api/v1/users/{userId}/deactivate",
			writable(usersDeactivate(handleDeactivateUser(log, a))))
		mux.Handle("POST /api/v1/users/{userId}/reactivate",
			writable(usersReactivate(handleReactivateUser(log, a))))
		mux.Handle("POST /api/v1/users/{userId}/roles",
			writable(rolesAssign(handleAssignUserRole(log, a))))
		mux.Handle("DELETE /api/v1/users/{userId}/roles/{roleId}",
			writable(rolesRevoke(handleRevokeUserRole(log, a))))
		mux.Handle("PATCH /api/v1/users/{userId}/permission-overrides",
			writable(usersUpdatePermissions(handleReplaceUserPermissionOverrides(log, a))))
		mux.Handle("PUT /api/v1/users/{userId}/manager",
			writable(usersUpdate(handleAssignUserManager(log, a))))
		mux.Handle("DELETE /api/v1/users/{userId}/manager",
			writable(usersUpdate(handleRemoveUserManager(log, a))))
		// ADR 0076 L8: the prompt a deactivation offers; works for an active or an inactive {userId}.
		mux.Handle("POST /api/v1/users/{userId}/reports/transfer",
			writable(usersUpdate(handleTransferReports(log, a))))
		mux.Handle("POST /api/v1/users", writable(usersCreate(handleCreateUser(log, a))))

		// Role management — permission-gated per ADR 0036/0068.
		rolesView := authn.RequirePermission(verifier, stampValidator, p.Roles.View)
		rolesCreate := authn.RequirePermission(verifier, stampValidator, p.Roles.Create)
		rolesUpdate := authn.RequirePermission(verifier, stampValidator, p.Roles.Update)
		rolesManage := authn.RequirePermission(verifier, stampValidator, p.Roles.Manage)
		mux.Handle("GET /api/v1/roles", rolesView(handleListRoles(log, a)))
		mux.Handle("GET /api/v1/roles/{roleId}", rolesView(handleGetRole(log, a)))
		mux.Handle("POST /api/v1/roles", writable(rolesCreate(handleCreateRole(log, a))))
		mux.Handle("PATCH /api/v1/roles/{roleId}", writable(rolesUpdate(handleUpdateRole(log, a))))
		mux.Handle("PUT /api/v1/roles/{roleId}/permissions",
			writable(rolesUpdate(handleReplaceRolePermissions(log, a))))
		mux.Handle("POST /api/v1/roles/{roleId}/permissions/grant",
			writable(rolesUpdate(handleGrantRolePermission(log, a))))
		mux.Handle("POST /api/v1/roles/{roleId}/permissions/revoke",
			writable(rolesUpdate(handleRevokeRolePermission(log, a))))
		// ADR 0054 — hierarchy sub-resource. Null/empty parent_role_id
		// in the body clears the parent (role becomes a root).
		mux.Handle("PATCH /api/v1/roles/{roleId}/parent",
			writable(rolesUpdate(handleSetRoleParent(log, a))))
		mux.Handle("POST /api/v1/roles/{roleId}/deactivate", writable(rolesManage(handleChangeRoleStatus(log, a, false))))
		mux.Handle("POST /api/v1/roles/{roleId}/reactivate", writable(rolesManage(handleChangeRoleStatus(log, a, true))))

		// Platform admin — all under /api/v1/platform/... gated on
		// RequirePlatform per multi-tenancy.md "Platform admin endpoints"
		// (rate-limited to 600/min/operator). Cross-tenant blast
		// radius lives here; per-request audit trail captured by the
		// existing platform middleware (impersonation flow lands in
		// A.7.b — these endpoints don't require an active session).
		mux.Handle("GET /api/v1/platform/tenants",
			platform(p.Platform.TenantsView)(handleListAllTenants(log, a)))
		// An operator must not suspend or edit their own person; composed
		// INSIDE the platform gate (DenySelfPerson is an inner middleware).
		notSelfPerson := authn.DenySelfPerson("personId")
		mux.Handle("GET /api/v1/platform/persons/{personId}",
			platform(p.Platform.UsersView)(handleGetPerson(log, a)))
		// Platform-only cross-tenant identity probe by email. Query-
		// param keyed (NOT path) — emails contain `@` + `.` which
		// confuse some URL parsers + access-log greps. Stripe/Auth0/
		// GitHub all do ?email= here for the same reason.
		mux.Handle("GET /api/v1/platform/persons",
			platform(p.Platform.UsersView)(handleGetPersonByEmail(log, a)))
		mux.Handle("GET /api/v1/platform/persons/{personId}/memberships",
			platform(p.Platform.UsersView)(handleListPersonMemberships(log, a)))
		mux.Handle("PATCH /api/v1/platform/persons/{personId}/profile",
			platform(p.Platform.UsersManage)(notSelfPerson(handleUpdatePersonProfile(log, a))))
		mux.Handle("POST /api/v1/platform/persons/{personId}/global-suspend",
			platform(p.Platform.UsersManage)(notSelfPerson(handleGlobalSuspendPerson(log, a))))
		mux.Handle("POST /api/v1/platform/persons/{personId}/lift-global-suspension",
			platform(p.Platform.UsersManage)(notSelfPerson(handleLiftPersonGlobalSuspension(log, a))))

		// Impersonation sessions per multi-tenancy.md "Impersonation".
		// Reason captured ONCE at session creation; subsequent
		// per-request use carries X-Impersonation-Session-Id (the
		// resolution middleware lands in a follow-up — for v0.2 these
		// endpoints manage the session lifecycle but the per-request
		// header pickup is post-launch operational work).
		mux.Handle("POST /api/v1/platform/impersonation/sessions",
			platform(p.Platform.ImpersonationManage)(handleCreateImpersonationSession(log, a)))
		// Ending a session needs only the platform anchor: the command deletes a
		// session solely when its operator is the caller (anyone else's id is the
		// idempotent no-op), so an operator who lost platform.impersonation.manage
		// can still close the session they opened.
		mux.Handle("DELETE /api/v1/platform/impersonation/sessions/{sessionId}",
			authn.RequirePlatform(verifier, stampValidator)(handleEndImpersonationSession(log, a)))
		mux.Handle("GET /api/v1/platform/impersonation/sessions",
			platform(p.Platform.ImpersonationManage)(handleListImpersonationSessions(log, a)))

		// The platform-access trail (ADR 0076 P5): what LeadKart staff did inside companies, with the
		// reason they gave at entry. Platform-reserved permission; the company never reads it.
		mux.Handle("GET /api/v1/platform/audit/access",
			platform(p.Platform.AuditView)(handleListPlatformAccess(log, a)))

		// Operator dashboard at-a-glance stats.
		mux.Handle("GET /api/v1/platform/stats",
			platform(p.Platform.TenantsView)(handlePlatformStats(log, a)))

		// Operator omni-search (Cmd+K) — parallel pg_trgm fanout
		// across persons + tenants per ADR 0040. Platform-only at
		// v0.2; tenant-scoped variant lands in a follow-up.
		// The route needs ANY of the two category permissions; handleSearch gates
		// each category on its own (persons: platform.users.view, tenants:
		// platform.tenants.view), so a tenants-only operator still searches tenants.
		mux.Handle("GET /api/v1/search",
			authn.RequirePlatform(verifier, stampValidator)(
				authn.RequireAnyPermission(verifier, stampValidator, p.Platform.TenantsView, p.Platform.UsersView)(
					handleSearch(log, a))))

		// Permission-elevation approval workflow (ADR 0055, ADR 0069 A6).
		//
		// Submit needs identity.meta.request_permission_elevation (below); the
		// other routes need RequireFreshStamp (auth) only: approve / deny are
		// decided by the authority policy inside the command under the tenant
		// lock (loading the requester's facts cannot happen in middleware),
		// get / list filter through the same policy, and cancel is
		// requester-only.
		// Submitting needs identity.meta.request_permission_elevation (every seeded
		// non-owner role holds it; tenant.admin implies it), checked at the route.
		mux.Handle("POST /api/v1/permission-requests",
			authn.RejectTenantScope(authn.RequirePermission(verifier, stampValidator, p.Meta.RequestPermissionElevation)(
				handleCreatePermissionRequest(log, a))))
		mux.Handle("GET /api/v1/permission-requests",
			authn.RejectTenantScope(auth(handleListPermissionRequests(log, a))))
		mux.Handle("GET /api/v1/permission-requests/{requestId}",
			authn.RejectTenantScope(auth(handleGetPermissionRequest(log, a))))
		mux.Handle("POST /api/v1/permission-requests/{requestId}/approve",
			authn.RejectTenantScope(auth(handleApprovePermissionRequest(log, a))))
		mux.Handle("POST /api/v1/permission-requests/{requestId}/deny",
			authn.RejectTenantScope(auth(handleDenyPermissionRequest(log, a))))
		mux.Handle("POST /api/v1/permission-requests/{requestId}/cancel",
			authn.RejectTenantScope(auth(handleCancelPermissionRequest(log, a))))

		// Audit-log reads per ADR 0027 (outbox doubles as audit) +
		// ADR 0038 (keyset pagination). Self-read is always allowed
		// (privacy default); tenant-scoped read goes through the
		// same path-tenant gate as the rest of /tenants/{id}
		// (authn.RequireTenantPermission, tenants.view in the path tenant).
		mux.Handle("GET /api/v1/auth/me/activity",
			auth(handleListMyAuditEvents(log, a)))
		// Sub-resource path (`/audit/events`) deliberately ≠ the by-slug
		// lookup's shape (`/by-slug/{slug}`) — both 2-segment tails would
		// trigger a Go 1.22 ServeMux pattern conflict (literal+wildcard
		// vs wildcard+literal in the same positions = ambiguous). Splitting
		// into `/audit/events` adds the literal "audit" segment at position
		// 5, making this route 6 segments deep — structurally distinct
		// from /by-slug/{slug}.
		mux.Handle("GET /api/v1/tenants/{tenantId}/audit/events",
			tenantView(handleListTenantAuditEvents(log, a)))
	}
}

// ----- Handlers --------------------------------------------------------------

func handleRegisterTenant(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req RegisterTenantRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		s, err := slug.New(req.Slug)
		if err != nil {
			writeBadField(w, ErrCodeInvalidSlug, "slug", err)
			return
		}
		addr, err := email.New(req.AdminEmail)
		if err != nil {
			writeBadField(w, ErrCodeInvalidEmail, "admin_email", err)
			return
		}

		out, err := a.Commands.RegisterTenant.Handle(r.Context(), command.RegisterTenantCommand{
			Slug:           s,
			LegalName:      req.LegalName,
			DisplayName:    req.DisplayName,
			AdminEmail:     addr,
			AdminPassword:  req.AdminPassword,
			AdminFirstName: req.AdminFirstName,
			AdminLastName:  req.AdminLastName,
		})
		switch {
		case writePasswordPolicyError(w, "admin_password", err):
			return
		case writePasswordWorkRefusal(w, err):
			return
		case errors.Is(err, command.ErrEmailHasActiveMembership):
			writeError(w, http.StatusConflict, ErrCodeEmailHasActiveMembership,
				"this email already has an active membership in another tenant")
			return
		case registerFieldRefusal(err):
			writeRegisterInvalid(w, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "register tenant failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}

		writeJSON(w, http.StatusCreated, RegisterTenantResponse{
			TenantID:     out.TenantID.String(),
			PersonID:     out.PersonID.String(),
			MembershipID: out.MembershipID.String(),
		})
	})
}

// registerFieldRefusal reports a registration refusal that names a request field:
// a company or admin name that is blank, too long or holds a refused character. Any
// other aggregate invariant (an internal one: the inputs it checks were validated
// before the command) is not a client error and stays a 500.
func registerFieldRefusal(err error) bool {
	var he *humantext.Error
	return errors.As(err, &he) && (errors.Is(err, tenant.ErrInvalid) || errors.Is(err, person.ErrInvalid))
}

// writeRegisterInvalid answers a registration whose company or admin name is
// refused: 422 tenant_invalid for legal_name / display_name, 422 person_invalid for
// the admin's name (the field is renamed to the request's admin_first_name /
// admin_last_name), with errors{<field>: [required | too_long | invalid_characters]}.
func writeRegisterInvalid(w http.ResponseWriter, err error) {
	var he *humantext.Error
	if !errors.As(err, &he) {
		return
	}
	if errors.Is(err, person.ErrInvalid) {
		writeInvalid(w, ErrCodePersonInvalid, &humantext.Error{Field: "admin_" + he.Field, Reason: he.Reason})
		return
	}
	writeInvalid(w, ErrCodeTenantInvalid, he)
}

// writePasswordPolicyError answers 422 password_policy_violation with the failed
// rule codes under field (RFC 9457 `errors` extension) when err is a
// [tenant.PasswordPolicyViolation]. The detail is a fixed sentence: the answer
// carries rule codes and never the password. It reports whether it wrote a
// response.
func writePasswordPolicyError(w http.ResponseWriter, field string, err error) bool {
	var v *tenant.PasswordPolicyViolation
	if !errors.As(err, &v) {
		return false
	}
	const detail = "password does not satisfy the tenant password policy"
	writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{
		Type:    problemType(ErrCodePasswordPolicyViolation),
		Title:   http.StatusText(http.StatusUnprocessableEntity),
		Status:  http.StatusUnprocessableEntity,
		Detail:  detail,
		Error:   ErrCodePasswordPolicyViolation,
		Message: detail,
		Errors:  map[string][]string{field: v.Rules},
	})
	return true
}

// argonBusyRetryAfter is the Retry-After (seconds) of a 503 from the password-work
// gate: roughly the queue timeout, enough for the queue to drain.
const argonBusyRetryAfter = "2"

// writePasswordWorkRefusal answers the two refusals any password-hashing route can
// meet before it has done any work: the gate is saturated (503 + Retry-After) or
// the person's attempt budget is spent (429 + Retry-After). It reports whether it
// wrote a response.
func writePasswordWorkRefusal(w http.ResponseWriter, err error) bool {
	var tooMany *command.TooManyAttemptsError
	switch {
	case errors.Is(err, argon2.ErrBusy):
		w.Header().Set("Retry-After", argonBusyRetryAfter)
		writeError(w, http.StatusServiceUnavailable, ErrCodeServiceBusy, "")
		return true
	case errors.As(err, &tooMany):
		secs := int(math.Ceil(tooMany.RetryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeError(w, http.StatusTooManyRequests, ErrCodeRateLimited, "")
		return true
	}
	return false
}

// resolveDeviceLabel derives a humane device label for the
// refresh-token family. Fallback chain when the client doesn't supply
// `device_label`:
//
//  1. trimmed `device_label` from the request body
//  2. trimmed User-Agent header (truncated to 128 chars)
//  3. the originating client address (httpmw.ClientAddress; never the BFF's)
//  4. literal "Unknown device"
//
// Matches Auth0 / Stripe / GitHub UX where the API derives the label so
// every client doesn't have to compute its own. The domain still
// requires a non-empty label per refreshtoken.NewFamily — the boundary
// is responsible for guaranteeing that invariant before the call.
const deviceLabelMaxLen = 128

func resolveDeviceLabel(supplied string, r *http.Request) string {
	if v := strings.TrimSpace(supplied); v != "" {
		return truncateLabel(v)
	}
	if ua := strings.TrimSpace(r.UserAgent()); ua != "" {
		return truncateLabel(ua)
	}
	if ip := httpmw.ClientIPFromContext(r.Context()); ip != "" {
		return ip
	}
	return "Unknown device"
}

func truncateLabel(s string) string {
	if len(s) <= deviceLabelMaxLen {
		return s
	}
	return s[:deviceLabelMaxLen]
}

func handleLogin(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req LoginRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		addr, err := email.New(req.Email)
		if err != nil {
			// Even malformed-email failures return the generic
			// invalid_credentials shape so an attacker can't probe
			// "what does this server consider a valid email?".
			writeInvalidCredentials(w, person.MaxFailedLogins-1)
			return
		}

		out, err := a.Commands.Login.Handle(r.Context(), command.LoginCommand{
			Email:       addr,
			Password:    req.Password,
			DeviceLabel: resolveDeviceLabel(req.DeviceLabel, r),
		})
		switch {
		case writePasswordWorkRefusal(w, err):
			return
		case errors.Is(err, command.ErrAccountLocked):
			// 423 Locked per RFC 4918 §11.3 + ADR 0053. Retry-After
			// header carries integer seconds until unlock per RFC 7231
			// §7.1.3 (the "delta-seconds" form, not the HTTP-date form
			// — easier for SPAs to consume).
			writeLockoutError(w, command.LockedUntilFromError(err))
			return
		case errors.Is(err, command.ErrInvalidCredentials):
			// Every login refusal carries the attempt's countdown (review RG1-M1), a right
			// password that opens no session included.
			left, _ := command.AttemptsLeftFromError(err)
			writeInvalidCredentials(w, left)
			return
		case errors.Is(err, command.ErrAccountSuspended):
			// The password was verified: naming the state tells a stranger nothing.
			writeError(w, http.StatusForbidden, ErrCodeAccountSuspended, "")
			return
		case errors.Is(err, command.ErrTenantSuspended):
			// The password was verified: naming the suspension tells a stranger nothing.
			writeError(w, http.StatusForbidden, ErrCodeTenantSuspended, "")
			return
		case errors.Is(err, command.ErrTenantNotActive):
			// Same rule: only after the password was verified.
			writeError(w, http.StatusForbidden, ErrCodeTenantNotActive, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "login failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}

		writeJSON(w, http.StatusOK, LoginResponse{
			AccessToken:          out.AccessToken,
			RefreshToken:         out.RefreshTokenPlain,
			AccessTokenExpiresAt: out.AccessTokenExpiresAt,
			TokenType:            "Bearer",
			MustChangePassword:   out.MustChangePassword,
		})
	})
}

// writeInvalidCredentials is the 401 of a refused sign-in with the tries left before
// the pause (web contract A-3). An address that is not a valid email never reaches the
// handler's counters, so it is told the countdown of a first attempt: the same number
// any address shows before its first failure, which says nothing about any account.
func writeInvalidCredentials(w http.ResponseWriter, attemptsLeft int) {
	writeJSON(w, http.StatusUnauthorized, ErrorResponse{
		Type:         problemType(ErrCodeInvalidCredentials),
		Title:        http.StatusText(http.StatusUnauthorized),
		Status:       http.StatusUnauthorized,
		Error:        ErrCodeInvalidCredentials,
		AttemptsLeft: attemptsLeft,
	})
}

// writeLockoutError emits the 423 Locked surface for Login's lockout
// branch per ADR 0053. Retry-After carries the seconds-until-unlock
// per RFC 7231 §7.1.3 delta-seconds form. lockedUntil may be zero
// (defensive — when LockedUntilFromError can't extract it); we still
// emit 423 + a default Retry-After equal to person.LockoutDuration to
// avoid leaking handler state.
func writeLockoutError(w http.ResponseWriter, lockedUntil time.Time) {
	writeLockoutErrorAt(w, lockedUntil, time.Now())
}

func writeLockoutErrorAt(w http.ResponseWriter, lockedUntil, now time.Time) {
	// Rounded UP: a client that waits the advertised time must not meet the
	// lock again for the sub-second remainder.
	retrySeconds := int(math.Ceil(lockedUntil.Sub(now).Seconds()))
	if retrySeconds <= 0 {
		// Defensive — locked-until is in the past or zero. Use a
		// reasonable default so the client backs off instead of
		// retrying immediately + producing the same 423.
		retrySeconds = int((15 * time.Minute).Seconds())
	}
	w.Header().Set("Retry-After", strconv.Itoa(retrySeconds))
	writeError(w, http.StatusLocked, ErrCodeAccountLocked, "")
}

func handleRefresh(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req RefreshRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}

		out, err := a.Commands.Refresh.Handle(r.Context(), command.RefreshCommand{
			RefreshTokenPlain: req.RefreshToken,
		})
		switch {
		case errors.Is(err, command.ErrSessionExpired):
			writeJSON(w, http.StatusUnauthorized, ErrorResponse{
				Type:   problemType(ErrCodeRefreshRejected),
				Title:  http.StatusText(http.StatusUnauthorized),
				Status: http.StatusUnauthorized,
				Error:  ErrCodeRefreshRejected,
				Reason: RefreshReasonSessionExpired,
			})
			return
		case errors.Is(err, command.ErrTenantSuspended):
			writeJSON(w, http.StatusUnauthorized, ErrorResponse{
				Type:   problemType(ErrCodeRefreshRejected),
				Title:  http.StatusText(http.StatusUnauthorized),
				Status: http.StatusUnauthorized,
				Error:  ErrCodeRefreshRejected,
				Reason: RefreshReasonTenantSuspended,
			})
			return
		case errors.Is(err, command.ErrTenantNotActive):
			writeJSON(w, http.StatusUnauthorized, ErrorResponse{
				Type:   problemType(ErrCodeRefreshRejected),
				Title:  http.StatusText(http.StatusUnauthorized),
				Status: http.StatusUnauthorized,
				Error:  ErrCodeRefreshRejected,
				Reason: RefreshReasonTenantNotActive,
			})
			return
		case errors.Is(err, command.ErrRefreshRejected):
			writeError(w, http.StatusUnauthorized, ErrCodeRefreshRejected, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "refresh failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}

		writeJSON(w, http.StatusOK, LoginResponse{
			AccessToken:          out.AccessToken,
			RefreshToken:         out.RefreshTokenPlain,
			AccessTokenExpiresAt: out.AccessTokenExpiresAt,
			TokenType:            "Bearer",
			MustChangePassword:   out.MustChangePassword,
		})
	})
}

func handleLogout(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req LogoutRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		if err := a.Commands.Logout.Handle(r.Context(), command.LogoutCommand{
			RefreshTokenPlain: req.RefreshToken,
			Reason:            req.Reason,
		}); err != nil {
			log.ErrorContext(r.Context(), "logout failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func handleChangePassword(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// PersonID comes from the verified JWT (Subject claim, set at
		// issuance per `security.md` "Access token: sub = PersonId").
		// RequireAuth has already populated ctx; missing claims here
		// is a wiring bug.
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || strings.TrimSpace(c.Subject) == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}

		var req ChangePasswordRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody,
				"request body is not valid JSON")
			return
		}

		err := a.Commands.ChangePassword.Handle(r.Context(), command.ChangePasswordCommand{
			PersonID: person.ID(c.Subject),
			// The caller's OWN tenant from the token, not an operator's acted-on
			// scope: change-password is self-service.
			TenantID:        tenant.ID(c.TenantID),
			CurrentPassword: req.CurrentPassword,
			NewPassword:     req.NewPassword,
		})
		switch {
		case writePasswordPolicyError(w, "new_password", err):
			return
		case writePasswordWorkRefusal(w, err):
			return
		case errors.Is(err, command.ErrIncorrectCurrentPassword):
			// 401 — same status as login's invalid_credentials so an
			// attacker holding a stolen access token can't distinguish
			// "wrong current password" from "user disabled" via timing
			// or response code.
			writeError(w, http.StatusUnauthorized, ErrCodeIncorrectCurrentPassword, "")
			return
		case errors.Is(err, command.ErrPasswordBreached):
			writeError(w, http.StatusUnprocessableEntity, ErrCodePasswordBreached,
				"this password appears in known breach databases; choose another")
			return
		case errors.Is(err, command.ErrPasswordSameAsCurrent):
			writeError(w, http.StatusUnprocessableEntity, ErrCodePasswordSameAsCurrent,
				"new password must differ from current password")
			return
		case errors.Is(err, command.ErrNewPasswordRequired) || errors.Is(err, command.ErrPersonIDRequired):
			// Domain-layer shape rejections — 400. PersonID-required
			// hitting here would be a wiring bug (RequireAuth + Subject
			// guard above should have short-circuited), but treat it as
			// invalid_body to avoid leaking server-state. Typed-sentinel
			// match per Russ Cox "Working with Errors in Go 1.13".
			writeError(w, http.StatusBadRequest, ErrCodeInvalidPassword, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "change password failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}

		w.WriteHeader(http.StatusNoContent)
	})
}

func handleListSessions(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || strings.TrimSpace(c.Subject) == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		views, err := a.Queries.ListSessions.Handle(r.Context(), query.ListSessionsQuery{
			PersonID:        person.ID(c.Subject),
			CurrentFamilyID: c.FamilyID,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "list sessions failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := ListSessionsResponse{Sessions: make([]SessionDto, 0, len(views))}
		for _, v := range views {
			out.Sessions = append(out.Sessions, SessionDto{
				FamilyID:    v.FamilyID,
				TenantID:    v.TenantID,
				DeviceLabel: v.DeviceLabel,
				CreatedAt:   v.CreatedAt,
				LastUsedAt:  v.LastUsedAt,
				IsCurrent:   v.IsCurrent,
			})
		}
		writeJSON(w, http.StatusOK, out)
	})
}

func handleRevokeSession(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || strings.TrimSpace(c.Subject) == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		familyID, ok := parseFamilyIDPath(w, r)
		if !ok {
			return
		}
		err := a.Commands.RevokeSession.Handle(r.Context(), command.RevokeSessionCommand{
			PersonID: person.ID(c.Subject),
			FamilyID: familyID,
		})
		switch {
		case errors.Is(err, command.ErrSessionNotFound):
			// 404 — collapses "wrong owner" + "doesn't exist" per security.md
			// enumeration-safety rule. The caller's OWN already-revoked family is
			// the idempotent 204 below (the command treats it as a no-op).
			writeError(w, http.StatusNotFound, ErrCodeSessionNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "revoke session failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// parseFamilyIDPath extracts + canonicalises {familyId}; writes the 400
// itself on failure.
func parseFamilyIDPath(w http.ResponseWriter, r *http.Request) (refreshtoken.FamilyID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("familyId"))
	if !ok {
		writeError(w, http.StatusBadRequest, ErrCodeInvalidFamilyID,
			"familyId path parameter must be a UUID")
		return "", false
	}
	return refreshtoken.FamilyID(id), true
}

func handleRevokeAllSessions(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || strings.TrimSpace(c.Subject) == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}

		// Body is OPTIONAL — empty body == default behaviour (revoke every active
		// family). A body that is present is read strictly: a misspelt flag
		// ({"exceptCurrent":true}) must not quietly become "revoke everything,
		// this device included".
		var req RevokeAllSessionsRequest
		if !decodeOptionalBody(w, r, &req) {
			return
		}

		var except refreshtoken.FamilyID
		if req.ExceptCurrent {
			// The access token carries the family (session) it was minted for; keep it.
			// A token without the claim (minted before it existed, or an impersonation
			// token, which has no session of its own) cannot say which session is the
			// current one, and "everything except the current one" must never quietly
			// become "everything": refuse, and the client refreshes and retries.
			if strings.TrimSpace(c.FamilyID) == "" {
				writeError(w, http.StatusConflict, ErrCodeCurrentSessionUnknown,
					"this access token does not name its session; refresh the token and retry")
				return
			}
			except = refreshtoken.FamilyID(c.FamilyID)
		}

		out, err := a.Commands.RevokeAllSessions.Handle(r.Context(), command.RevokeAllSessionsCommand{
			PersonID:       person.ID(c.Subject),
			ExceptFamilyID: except,
			Reason:         req.Reason,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "revoke all sessions failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		writeJSON(w, http.StatusOK, RevokeAllSessionsResponse{
			RevokedCount: out.RevokedCount,
		})
	})
}

// passwordResetResponseFloor is the earliest the request-password-reset answer
// leaves the server (ADR 0068 D12): the known-account path persists a reset token
// and the unknown-account path does not, so without a floor the response time says
// whether the address has an account. It must exceed the p99 of the known-account
// path (one indexed lookup plus one row update, single-digit milliseconds); 300 ms
// leaves two orders of magnitude of headroom and is imperceptible on an emailed flow.
const passwordResetResponseFloor = 300 * time.Millisecond

// handleRequestPasswordReset applies the response floor INSIDE the handler, not at
// the registration: the route scanner admits only authn functions as outer wrappers
// of a registered handler, and this route is anonymous.
func handleRequestPasswordReset(log *slog.Logger, a app.Application) http.Handler {
	return newRequestPasswordResetHandler(log, a, httpmw.MinDuration(passwordResetResponseFloor))
}

// newRequestPasswordResetHandler is the handler over a given floor middleware, so
// a test can inject a clock (see TestRequestPasswordReset_*).
func newRequestPasswordResetHandler(log *slog.Logger, a app.Application, floor httpmw.Middleware) http.Handler {
	return floor(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req RequestPasswordResetRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		// Per Auth0/Okta canon: the EXISTENCE of the email is not
		// disclosed. Even malformed-email failures collapse into the
		// same 204 response so the wire shape never reveals "we
		// rejected your input" vs "no such account".
		addr, err := email.New(req.Email)
		if err != nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err := a.Commands.RequestPasswordReset.Handle(r.Context(), command.RequestPasswordResetCommand{
			Email: addr,
		}); err != nil {
			log.ErrorContext(r.Context(), "request password reset failed", "err", err)
			// Even on internal error, return 204 to avoid leaking
			// presence info via differentiated status codes. The
			// server-side log carries the diagnostic.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

func handleResetPassword(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ResetPasswordRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.ConfirmPasswordReset.Handle(r.Context(), command.ConfirmPasswordResetCommand{
			RawToken:    req.Token,
			NewPassword: req.NewPassword,
		})
		switch {
		case writePasswordPolicyError(w, "new_password", err):
			return
		case writePasswordWorkRefusal(w, err):
			return
		case errors.Is(err, command.ErrResetTokenInvalid):
			writeError(w, http.StatusBadRequest, ErrCodeResetTokenInvalid, "")
			return
		case errors.Is(err, command.ErrPasswordBreached):
			writeError(w, http.StatusUnprocessableEntity, ErrCodePasswordBreached,
				"this password appears in known breach databases; choose another")
			return
		case errors.Is(err, command.ErrPasswordSameAsCurrent):
			writeError(w, http.StatusUnprocessableEntity, ErrCodePasswordSameAsCurrent,
				"new password must differ from current password")
			return
		case errors.Is(err, command.ErrNewPasswordRequired):
			// Typed-sentinel match per Russ Cox "Working with Errors in Go 1.13".
			writeError(w, http.StatusBadRequest, ErrCodeInvalidPassword, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "reset password failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func handleRequestEmailChange(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || strings.TrimSpace(c.Subject) == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		var req RequestEmailChangeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		newAddr, err := email.New(req.NewEmail)
		if err != nil {
			writeBadField(w, ErrCodeInvalidEmail, "new_email", err)
			return
		}
		err = a.Commands.RequestEmailChange.Handle(r.Context(), command.RequestEmailChangeCommand{
			PersonID: person.ID(c.Subject),
			NewEmail: newAddr,
		})
		switch {
		case errors.Is(err, command.ErrEmailAlreadyTaken):
			// Anti-enumeration: collapse to 204 (same shape as
			// successful submission). A 409 here would let any
			// authenticated user probe the email space (try every
			// candidate, observe 204 vs 409). Auth0 / Okta /
			// Microsoft Entra ID canon: change-email flows MUST NOT
			// disclose target-email registration status. The
			// confirmation step (POST /confirm-email-change) still
			// fails on the unique-index constraint at apply time —
			// the user just learns later, not during enumeration.
			// The originating request is silently dropped + audit
			// logged for SIEM forensics.
			log.WarnContext(r.Context(), "email-change request collapsed to 204 (target already taken)",
				"person_id", c.Subject)
			w.WriteHeader(http.StatusNoContent)
			return
		case errors.Is(err, command.ErrEmailChangeRejected):
			// Same anti-enumeration policy: a request rejected
			// (e.g. trying to set the same email already on the
			// account) collapses to 204. Domain-shape errors are
			// not user-facing here.
			log.WarnContext(r.Context(), "email-change request collapsed to 204 (rejected)",
				"person_id", c.Subject)
			w.WriteHeader(http.StatusNoContent)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "request email change failed", "err", err)
			// Even on internal errors, return 204 to avoid
			// revealing failure-shape differentially. Server-side
			// log carries the diagnostic.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func handleConfirmEmailChange(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ConfirmEmailChangeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.ConfirmEmailChange.Handle(r.Context(), command.ConfirmEmailChangeCommand{
			RawToken: req.Token,
		})
		switch {
		case errors.Is(err, command.ErrEmailChangeTokenInvalid):
			writeError(w, http.StatusBadRequest, ErrCodeEmailChangeTokenInvalid, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "confirm email change failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// ----- Helpers ---------------------------------------------------------------

// writeJSON encodes body to w with status code. Sets Content-Type +
// best-effort-encodes; errors at this point are unrecoverable (partial
// body already on the wire), so we log nothing.
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// writeError emits the canonical error shape. message is optional —
// many error paths return an empty string to avoid leaking details
// (e.g. invalid_credentials NEVER says "wrong password" vs "no such
// user"; ADR 0044 enumeration safety).
//
// The wire shape is RFC 9457 Problem Details + LeadKart legacy
// fields. Title + Type are auto-derived from the code for HTTP-level
// consistency; clients on the new shape can branch on `type`/`status`/
// `errors`; clients on the legacy shape continue to branch on `error`.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, ErrorResponse{
		Type:    problemType(code),
		Title:   http.StatusText(status),
		Status:  status,
		Detail:  message,
		Error:   code,
		Message: message,
	})
}

// writeValidationError emits a 422 Unprocessable Entity with field-
// level errors per RFC 9457 §3.1 extension fields.
//
// fields maps wire-shape JSON field names (snake_case) to a list of
// validation messages. Multiple messages per field are common
// (password rules: "too short" + "no digit" + "no symbol").
//
// Use this from handlers that perform multi-field validation
// (RegisterTenant, ChangePassword, UpdateTenantStatutory, CreateUser).
// Single-field validation failures (e.g. invalid slug, invalid email)
// continue to use writeError — there's no field-level structure to
// surface.
//
// detail is the top-level human-readable summary ("One or more fields
// are invalid"); per-field detail goes in the fields map.
//
//nolint:unused // RFC 9457 infrastructure; incremental per-handler adoption in follow-up PRs
func writeValidationError(w http.ResponseWriter, detail string, fields map[string][]string) {
	writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{
		Type:    problemType(ErrCodeValidationFailed),
		Title:   http.StatusText(http.StatusUnprocessableEntity),
		Status:  http.StatusUnprocessableEntity,
		Detail:  detail,
		Error:   ErrCodeValidationFailed,
		Message: detail,
		Errors:  fields,
	})
}

// writeBadField answers a 400 for a request field that failed its value-object
// parse (invalid_slug, invalid_email): the same status and error code as before,
// plus errors{<field>: [<code>]} so a form can mark the field. The message keeps
// the parser's wording and never echoes the offending value.
func writeBadField(w http.ResponseWriter, code, field string, err error) {
	writeJSON(w, http.StatusBadRequest, ErrorResponse{
		Type:    problemType(code),
		Title:   http.StatusText(http.StatusBadRequest),
		Status:  http.StatusBadRequest,
		Detail:  err.Error(),
		Error:   code,
		Message: err.Error(),
		Errors:  map[string][]string{field: {code}},
	})
}

// writeInvalid answers an aggregate-invariant refusal (an ErrInvalid-class error
// the route already maps to a 422 code) as 422 under that code. A refusal for text
// that holds control, direction-override or invisible characters
// ([humantext.Error]) also carries `errors{<field>: ["invalid_characters"]}` so a
// form can mark the field; any other refusal keeps its message as before. The
// answer never echoes the offending value.
func writeInvalid(w http.ResponseWriter, code string, err error) {
	var he *humantext.Error
	if !errors.As(err, &he) {
		writeError(w, http.StatusUnprocessableEntity, code, err.Error())
		return
	}
	writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{
		Type:    problemType(code),
		Title:   http.StatusText(http.StatusUnprocessableEntity),
		Status:  http.StatusUnprocessableEntity,
		Detail:  he.Error(),
		Error:   code,
		Message: he.Error(),
		Errors:  map[string][]string{he.Field: {he.WireCode()}},
	})
}

// problemType returns the canonical Problem Details `type` URI for an
// error code per RFC 9457 §3.1.1. Convention: opaque slug under the
// LeadKart API base. Clients should treat the URI as an opaque
// identifier; not a deref-able link in v0.2.
func problemType(code string) string {
	if code == "" {
		return ""
	}
	return "https://leadkart.api/errors/" + code
}

// writeMutationResult is the canonical "mutation succeeded" response
// emitter. When body is nil → 204 No Content (the current default).
// When body is non-nil → 200 OK + body — matches Stripe / GitHub /
// Auth0 canon where mutations return the updated resource so the
// frontend doesn't need a follow-up GET.
//
// Migration plan (incremental per ADR 0046 — to land in a follow-up
// PR): each PATCH/POST mutation handler is upgraded to load the
// post-state + pass it here. Existing handlers calling the old
// shape (writeJSON with status 204) keep working — this is purely
// additive.
//
// Example future adoption:
//
//	// After the command succeeds:
//	updated, err := a.Queries.GetTenant.Handle(ctx, query.GetTenantQuery{TenantID: id})
//	if err != nil { ... }
//	writeMutationResult(w, projectViewToDto(updated))
//
// The 200+body shape is the canonical mutation response for SPAs that
// do optimistic updates and need server-canonical post-state.
//
//nolint:unused // A.8 infrastructure; incremental per-handler adoption in follow-up PRs
func writeMutationResult(w http.ResponseWriter, body any) {
	if body == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, body)
}
