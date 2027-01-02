// authz_arch_test.go — ADR 0068: every route is authorised, not merely
// authenticated.
package architecture_test

import (
	"slices"
	"testing"
)

// selfServiceRoutes is the PINNED list of routes with no permission gate: they
// are public (credential exchange, health/docs), act
// solely on the caller's own Person / session / inbox, or carry handler-inline
// authorisation mandated by an ADR. It is asserted EXACTLY: a route without an
// authorising gate that is not listed fails, and an entry that is not
// registered, or that does carry an authorising gate, fails. Additions are a
// deliberate, reviewed decision with a reason.
var selfServiceRoutes = map[string]string{
	// Public: credential exchange (ADR 0011, ADR 0053).
	"POST /api/v1/auth/login":   "public: credential exchange",
	"POST /api/v1/auth/refresh": "public: refresh-token exchange",
	"POST /api/v1/auth/logout":  "public: revokes the presented refresh family",
	// Public: a company's enquiry form (PBI-74); the form key in the path names the company, and it is rate limited.
	"GET /api/v1/crm/web-forms/{formKey}":            "public: the form's title",
	"POST /api/v1/crm/web-forms/{formKey}/enquiries": "public: a stranger sends an enquiry with consent",
	// Public: the sign-in captcha (ADR 0093).
	"GET /api/v1/auth/login/challenges": "public: a sign-in captcha; no account is involved",
	// The requester's own export (ADR 0094); the file also checks the export's permissions.
	"GET /api/v1/exports/{id}":      "requester only: the state of the caller's own export",
	"GET /api/v1/exports/{id}/file": "requester only: the handler checks the export's permissions",
	// Public: a shared document (ADR 0091); the share token in the path is the credential.
	"GET /api/v1/shared-documents/{shareTokenId}": "public: the share token in the path is the credential",
	// Public: the company choice (ADR 0079) — the signed company-choice token a right password
	// earned is the credential; it names the person and the memberships offered.
	"POST /api/v1/auth/login/companies": "public: lists what a company-choice token offers",
	"POST /api/v1/auth/login/company":   "public: exchanges a company-choice token for a session",
	// Public: the second factor at sign-in (production lane Task 14); the signed MFA challenge token a
	// right password earned is the credential, and names the person and the memberships proved.
	"POST /api/v1/auth/login/mfa":                        "public: exchanges an MFA challenge and a code for a session or a company choice",
	"POST /api/v1/auth/login/mfa/enrolment":              "public: the MFA challenge's unconfirmed factor (its secret, once per challenge)",
	"POST /api/v1/auth/login/mfa/enrolment/confirmation": "public: confirms the challenge's factor; recovery codes and the session or company choice",
	// Self-service identity: the caller's own credential, sessions, activity.
	"POST /api/v1/auth/change-password":       "self: own credential (ADR 0053)",
	"GET /api/v1/auth/sessions":               "self: own refresh families",
	"DELETE /api/v1/auth/sessions/{familyId}": "self: own refresh family (owner-checked in command)",
	"DELETE /api/v1/auth/sessions":            "self: own refresh families",
	"GET /api/v1/auth/me/capabilities":        "self: projection of the caller's own token",
	"GET /api/v1/auth/me/activity":            "self: own activity",
	"GET /api/v1/auth/me/preferences":         "self: own saved look, keyed on the token subject",
	"PUT /api/v1/auth/me/preferences":         "self: own saved look, keyed on the token subject",
	"GET /api/v1/home/layouts":                "self: own widget layout, keyed on the token's membership",
	"PUT /api/v1/home/layouts":                "self: own widget layout, keyed on the token's membership",
	"POST /api/v1/home/layout-resets":         "self: own widget layout, keyed on the token's membership",
	// Staff two-step sign-in (production lane Task 15): the caller's own second factor and session.
	"POST /api/v1/auth/step-up":                       "self: a code of the caller's own factor steps up their own session",
	"GET /api/v1/auth/me/mfa":                         "self: the caller's own second factor",
	"POST /api/v1/auth/me/mfa/enrolment":              "self: staff replace the caller's own held factor (a step-up first)",
	"POST /api/v1/auth/me/mfa/enrolment/confirmation": "self: confirms the caller's own factor",
	"POST /api/v1/auth/me/mfa/recovery-codes":         "self: the caller's own recovery codes, after a step-up",
	// ADR 0079: the caller's own session, moved to one of their own Active memberships (the
	// command refuses any other: not_yours).
	"POST /api/v1/auth/company-switches": "self: own session, to one of the caller's own Active memberships",
	// Platform anchor only: the command ends a session solely when its operator is the caller.
	"DELETE /api/v1/platform/impersonation/sessions/{sessionId}": "self: ends the caller's own impersonation session (platform-anchored; any other session id is the idempotent no-op)",
	// Permission requests (REJECT scope): ADR 0055 section 8, handler-inline authority.
	"GET /api/v1/permission-requests":                      "ADR 0055 §8 + ADR 0069 A6: own requests; the approver queue is filtered through the authority policy",
	"GET /api/v1/permission-requests/{requestId}":          "ADR 0055 §8 + ADR 0069 A6: the requester and anyone who may deny it, decided by the authority policy in the handler",
	"POST /api/v1/permission-requests/{requestId}/approve": "ADR 0069 A6: decided by authority.MayApprove / MayDeny inside the command",
	"POST /api/v1/permission-requests/{requestId}/deny":    "ADR 0069 A6: decided by authority.MayApprove / MayDeny inside the command",
	"POST /api/v1/permission-requests/{requestId}/cancel":  "ADR 0055 §8: handler-inline requester-only",
	// Email-change requests (REJECT scope): ADR 0078, handler-inline credential authority.
	"POST /api/v1/email-change-requests":                     "ADR 0078: the caller's own request (the requester is the token's membership)",
	"GET /api/v1/email-change-requests":                      "ADR 0078: own requests; the approver queue is filtered through authority.MayManageCredentials",
	"GET /api/v1/email-change-requests/{requestId}":          "ADR 0078: the requester and anyone who may decide it, decided by authority.MayManageCredentials in the handler",
	"POST /api/v1/email-change-requests/{requestId}/approve": "ADR 0078: decided by authority.MayManageCredentials inside the command, under the tenant lock",
	"POST /api/v1/email-change-requests/{requestId}/deny":    "ADR 0078: decided by authority.MayManageCredentials inside the command, under the tenant lock",
	"POST /api/v1/email-change-requests/{requestId}/cancel":  "ADR 0078: handler-inline requester-only",
	// Saved list views (W3 lists plan 5, E3): a member's own views; no permission applies.
	"GET /api/v1/saved-views":                     "self: the caller's own views of a list, plus their managers' team views",
	"POST /api/v1/saved-views":                    "self: saves a view owned by the caller",
	"PATCH /api/v1/saved-views/{viewId}":          "self: the creator only, any other caller is 404",
	"POST /api/v1/saved-views/{viewId}/archivals": "handler-inline: the creator or a company admin",
	"PUT /api/v1/saved-view-defaults":             "self: the caller's own default for a list",
	// The Home (REJECT scope): every member's landing page (web review RW1-I1, controller ruling).
	"GET /api/v1/home/summary": "handler-inline authority: each widget is gated by its own app's permission (authn.Satisfies) and absent otherwise; a member who may see none gets 200 with no widget",
	// Own people records (REJECT scope).
	"GET /api/v1/people/daily-reports":                         "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/daily-reports/{dailyReportId}":         "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/month-summary":                         "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/reviews":                               "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/reviews/{reviewId}":                    "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/attendance-days/me":                    "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/attendance-days":                       "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/attendance-days/{dayId}":               "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/attendance-corrections":                "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/attendance-corrections/{correctionId}": "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/attendance-month-summaries":            "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/sign-ins":                              "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/leave-requests":                        "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/leave-requests/{requestId}":            "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/leave-balances":                        "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/daily-reports/today":                   "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/people/leave-types":                           "self: the company's leave types name your own balances and requests (owner rule)",
	"GET /api/v1/tasks/series":                                 "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/tasks/series/{seriesId}":                      "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/tasks/work-items":                             "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/tasks/work-items/dashboard":                   "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/tasks/work-items/{workItemId}":                "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/tasks/work-items/{workItemId}/assignments":    "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/tasks/work-items/{workItemId}/reviews":        "self: your own records need no permission (owner rule); the handler's scope adds others only with a read permission",
	"GET /api/v1/notifications":                                "self: the caller's own inbox (owner rule)",
	"GET /api/v1/notifications/unread-count":                   "self: the caller's own inbox (owner rule)",
	"GET /api/v1/notifications/preferences":                    "self: the caller's own notification settings (owner rule)",
	// Own figures (REJECT scope).
	"GET /api/v1/analytics/activity-targets":              "self: your own figures need no permission (owner rule); the handler's scope adds others only with view_team or tenant.admin",
	"GET /api/v1/analytics/leaderboards":                  "self: your own figures need no permission (owner rule); the handler's scope adds others only with view_team or tenant.admin",
	"GET /api/v1/analytics/reports/follow-up-compliances": "self: your own figures need no permission (owner rule); the handler's scope adds others only with view_team or tenant.admin",
	"GET /api/v1/analytics/reports/rep-activities":        "self: your own figures need no permission (owner rule); the handler's scope adds others only with view_team or tenant.admin",
	"GET /api/v1/analytics/scorecards":                    "self: your own figures need no permission (owner rule); the handler's scope adds others only with view_team or tenant.admin",
	"GET /api/v1/analytics/scorecards/{membershipId}":     "self: your own figures need no permission (owner rule); the handler's scope adds others only with view_team or tenant.admin",
	// Infrastructure served by cmd/api: no tenant data.
	"GET /{$}":          "infra: root redirect to docs",
	"GET /favicon.ico":  "infra",
	"GET /openapi.yaml": "infra: the spec",
	"GET /docs":         "infra: API reference",
	"GET /docs/":        "infra: API reference assets",
}

// TestArch_MutatingRoutesRequireAuthorization (name kept: ADR 0068 cites it)
// fails when ANY registered route, GETs and the IGNORE group included, carries
// no authorising gate (authn.RequirePermission / RequireAnyPermission /
// RequireTenantPermission / RequirePermissionOrSelf / RequirePlatformGate)
// and is not in selfServiceRoutes; when a registration cannot be read by the
// shared scanner; or when selfServiceRoutes is stale. Authentication or
// platform-tenant membership alone is never authorisation.
//
// Scope: production — every non-test file under each module's ports/ and cmd/api.
//
// arch-test:no-negative-fixture (RED proof: wrap any identity route in `auth(` → this test fails; synthetic offenders in TestRouteScanner_VerdictRejectsUnauthorisedAndMisplacedGates)
func TestArch_MutatingRoutesRequireAuthorization(t *testing.T) {
	t.Parallel()
	routes, offences := scanAllRoutes(t)
	failOnOffences(t, offences)
	if len(routes) == 0 {
		t.Fatal("scanner found no routes")
	}
	registered := map[string]routeReg{}
	var unlisted []string
	for _, reg := range routes {
		registered[reg.Pattern] = reg
		for _, p := range routeVerdict(reg, selfServiceRoutes) {
			t.Errorf("%s:%d %s — %s", reg.File, reg.Line, reg.Pattern, p)
		}
		if _, ok := selfServiceRoutes[reg.Pattern]; ok && reg.has(tagAuthz) {
			t.Errorf("selfServiceRoutes entry %q carries an authorising gate — remove it from the list", reg.Pattern)
		}
		if !reg.has(tagAuthz) {
			unlisted = append(unlisted, reg.Pattern)
		}
	}
	for key := range selfServiceRoutes {
		if _, ok := registered[key]; !ok {
			t.Errorf("selfServiceRoutes entry %q is not registered by any module — remove it", key)
		}
	}
	slices.Sort(unlisted)
	t.Logf("routes without an authorising gate: %q", unlisted)
}
