package authn

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/actclaim"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/stepup"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// TenantScopeHeader is the ADR 0039 operator scope override header.
const TenantScopeHeader = "X-Tenant-Id"

// ScopeActReason is the act-claim reason stamped on every request an operator
// runs in a foreign tenant through the header. With the operator person id as
// act_operator_id it makes the outbox and audit rows of a scoped write durably
// attributable (ADR 0056), where the INFO log line alone is not.
const ScopeActReason = "tenant-via-header"

// ScopeActReasonPath is the act-claim reason for an anchored operator acting in
// a foreign tenant through the URL alone (a /tenants/{tenantId}/... route with
// no X-Tenant-Id): the same durable attribution, a different provenance.
const ScopeActReasonPath = "tenant-via-path"

// ScopeActReasonPlatform is the act-claim reason for an anchored operator
// running a platform-gated route ([RequirePlatformGate]) with no scope claim
// already on the request: header-less lifecycle calls, hard delete, platform
// person operations, platform-module writes. It makes the operator's person
// id durable on every outbox and audit row those routes write.
const ScopeActReasonPlatform = "platform-route"

// TenantScopeReasonHeader carries the reason an operator gives for entering a company through
// [TenantScopeHeader] (ADR 0076 P3). It is required whenever the header selects a company other
// than the operator's own; the web's server keeps the reason with the scope cookie and sends it
// on every scoped call. The reason is stored with the platform-access record of each request.
const TenantScopeReasonHeader = "X-Tenant-Scope-Reason"

// MaxScopeReasonLen is the longest reason accepted, in characters.
const MaxScopeReasonLen = 500

const (
	errCodeTenantScopeReason       = "tenant_scope_reason_required"
	errCodeInvalidTenantScope      = "invalid_tenant_scope"
	errCodeTenantScopeNotFound     = "tenant_scope_not_found"
	errCodeTenantScopeConflict     = "tenant_scope_conflict"
	errCodeTenantScopeNotSupported = "tenant_scope_not_supported"
	errCodeTenantScopeForbidden    = "tenant_scope_forbidden"
	errCodeTenantScopeReadOnly     = "tenant_scope_read_only"
	errCodeTenantNotActive         = "tenant_not_active"
	errCodeInternal                = "internal_error"
	errCodeStepUpRequired          = "step_up_required"
)

// TenantScopeState is what a header-supplied target tenant looks like to the
// scope gate.
type TenantScopeState int

const (
	// TenantScopeUnknown means no such tenant. Never scoped into.
	TenantScopeUnknown TenantScopeState = iota
	// TenantScopeActive means scope reads and writes are allowed.
	TenantScopeActive
	// TenantScopeInactive means not active (suspended or pending). Scope reads and the
	// tenant lifecycle routes are allowed; other writes are 409.
	TenantScopeInactive
)

// TenantLookupFunc resolves a header-supplied target tenant. A func type, not
// an interface: ports/ never declares interfaces
// (TestArch_PortsAdaptersDontDefineInterfaces); identity/ports provides the
// app-backed implementation (ports.TenantScopeResolver.Lookup).
type TenantLookupFunc func(ctx context.Context, tenantID string) (TenantScopeState, error)

// scopeRequest is what TenantScope stashes on ctx: the raw header values and
// the collaborators the auth gate needs to validate them once the caller's
// token and stamp are known to be good. Nothing is validated, looked up or
// logged until then (ADR 0068 D7).
type scopeRequest struct {
	values []string
	lookup TenantLookupFunc
	log    *slog.Logger
	// access is set by the auth gate when it accepts a foreign company for this request; the
	// outermost TenantScope wrapper completes it with the answer and hands it to the recorder.
	access *ScopeAccess
	// tableIgnored: the central table says the header does not apply to this
	// route. It binds only a route that carries no registration marker.
	tableIgnored bool
	// stepUp is the step-up window every foreign-company request needs (nil: none asked).
	stepUp *stepUpWindow
	// done/effective memoise the decision: nested auth gates call applyScope
	// again (each re-binds the caller's own tenant), and the second call must
	// cost no lookup and no log line.
	done      bool
	effective string
}

type scopeRequestKey struct{}

// tenantLookupKey carries the tenant-status lookup to the auth gate on a request that
// has no X-Tenant-Id header, for the gate's own use: an impersonation token's writes
// ask whether the company it acts in is still active.
type tenantLookupKey struct{}

// TenantScope implements ADR 0039 clauses 1-2 (ADR 0068 D7). It is the ONE
// place the header is read, and it only stashes the raw value together with
// what the central table says about the route (see scope_policy.go); a route's
// own registration marker, which TenantScope cannot see from outside the mux,
// overrides the table when the auth gate applies the scope. The auth
// gate ([RequireFreshStamp]) applies it after the token and security stamp
// pass: X-Tenant-Id is honoured only for slug-anchored, non-impersonation
// platform operators and ignored for everyone else. Wrap the whole mux.
func TenantScope(lookup TenantLookupFunc, log *slog.Logger, opts ...TenantScopeOption) func(http.Handler) http.Handler {
	if lookup == nil || log == nil {
		panic("authn: TenantScope lookup and log required")
	}
	var cfg tenantScopeConfig
	for _, o := range opts {
		o(&cfg)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The request holder exists on EVERY request, header or not: a path-tenant route
			// (/tenants/{tenantId}/...) enters a foreign company with no header at all and must
			// reach the same reason check and access record (review G4 I-1).
			values := r.Header.Values(TenantScopeHeader)
			sr := &scopeRequest{values: values, lookup: lookup, log: log, tableIgnored: scopeIgnoredOn(r), stepUp: cfg.stepUp}
			ctx := context.WithValue(r.Context(), tenantLookupKey{}, lookup)
			ctx = context.WithValue(ctx, scopeRequestKey{}, sr)
			if cfg.record == nil {
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
			started := cfg.now()
			next.ServeHTTP(sw, r.WithContext(ctx))
			// A write's access is carried by its one write record ([AuditWrites], ADR 0087): one row
			// per write. The scope trail records the reads.
			if sr.access != nil && isReadMethod(sr.access.Method) {
				sr.access.Status = sw.status
				sr.access.Duration = cfg.now().Sub(started)
				access := *sr.access
				record(r.Context(), func(ctx context.Context) { cfg.record(ctx, access) })
			}
		})
	}
}

// ScopeAccess is the durable record of one request an operator ran in a foreign company
// through the operator scope (the X-Tenant-Id header or the path door, ADR 0076 P4). A read is
// recorded as such; a write's access rides on its one [WriteRecord] (ADR 0087).
type ScopeAccess struct {
	OperatorPersonID string
	TenantID         string
	Method           string
	// Route is the matched pattern ("GET /api/v1/users/{userId}"), never the raw path.
	Route string
	// PathIDs are the path values of that pattern by name.
	PathIDs  map[string]string
	Status   int
	Reason   string
	Duration time.Duration
	// Door is the act reason of the door the operator came through: [ScopeActReason] (the
	// X-Tenant-Id header) or [ScopeActReasonPath] (a company id in the path).
	Door string
}

// ScopeAccessRecorder persists one [ScopeAccess] once the handler returned, under a deadline of
// [AuditWriteTimeout]. It must not
// fail the request: a failed write is the recorder's to log and count.
type ScopeAccessRecorder func(ctx context.Context, a ScopeAccess)

// TenantScopeOption configures [TenantScope].
type TenantScopeOption func(*tenantScopeConfig)

type tenantScopeConfig struct {
	record ScopeAccessRecorder
	now    func() time.Time
	stepUp *stepUpWindow
}

// stepUpWindow is the scope gate of the staff two-step sign-in (spec call 9): an operator who holds
// a second factor (the token's amr, or a live factor the session guard records: round 2 item 3), or
// any operator when the mode is required, needs a step-up in the last [mfa.StepUpLastsFor] for every
// request into another company.
type stepUpWindow struct {
	required bool
	now      func() time.Time
	holds    SecondFactorHeld
}

// SecondFactorHeld answers whether the person holds a live second factor, from the session guard the
// auth gate read for this request (adapters.SecurityStampValidator.HoldsSecondFactor: a cache hit).
type SecondFactorHeld func(ctx context.Context, personID string) (bool, error)

// refuses reports whether c's last step-up is too old for a request into another company. Outside
// required, a token whose amr lacks the factor is asked too when the operator holds one (a session
// signed in before the factor); a guard that cannot answer asks (fail closed).
func (s *stepUpWindow) refuses(ctx context.Context, c *tokenclaims.Claims) bool {
	if s == nil {
		return false
	}
	if !s.required && !c.HasSecondFactor() {
		if held, err := s.holds(ctx, c.Subject); err == nil && !held {
			return false
		}
	}
	return !stepup.SteppedUpWithin(c.StepUpTime(), s.now(), stepup.StepUpLastsFor)
}

const stepUpMsg = "a step-up with your second factor is required to act in another company"

// WithStepUpWindow makes [TenantScope] refuse a request into another company (header or path door)
// with 403 step_up_required when the operator's last step-up is [mfa.StepUpLastsFor] old or more.
// It asks every operator when required (the staff mode is required), else an operator who holds a
// second factor: the token's amr says so, or holds does. The operator's own company never asks.
func WithStepUpWindow(required bool, now func() time.Time, holds SecondFactorHeld) TenantScopeOption {
	if now == nil || holds == nil {
		panic("authn: WithStepUpWindow clock and second-factor reader required")
	}
	return func(c *tenantScopeConfig) { c.stepUp = &stepUpWindow{required: required, now: now, holds: holds} }
}

// WithScopeAccessRecorder makes [TenantScope] hand every accepted foreign-company READ to rec, its
// duration measured on now (the composition root's clock). Writes are [AuditWrites]' (ADR 0087).
func WithScopeAccessRecorder(rec ScopeAccessRecorder, now func() time.Time) TenantScopeOption {
	if rec == nil || now == nil {
		panic("authn: WithScopeAccessRecorder recorder and clock required")
	}
	return func(c *tenantScopeConfig) { c.record, c.now = rec, now }
}

// statusWriter remembers the status a handler wrote, for the access record.
type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status, w.wroteHeader = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the real writer (flush, deadlines).
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush keeps http.Flusher working for streaming handlers now that every response is wrapped.
func (w *statusWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

// pathNameRE finds the wildcard names of a ServeMux pattern.
var pathNameRE = regexp.MustCompile(`\{([A-Za-z0-9_]+)(?:\.\.\.)?\}`)

// pathIDsOf lists the path values the matched pattern names, as the audit keeps them ([recordedPathValue]).
func pathIDsOf(r *http.Request) map[string]string {
	out := map[string]string{}
	for _, m := range pathNameRE.FindAllStringSubmatch(r.Pattern, -1) {
		if v := r.PathValue(m[1]); v != "" {
			out[m[1]] = recordedPathValue(v)
		}
	}
	return out
}

func anyNonBlank(values []string) bool {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// ----- Per-route scope handling --------------------------------------------

type scopeRouteKind int

const (
	scopeHonour        scopeRouteKind = iota // default: the header selects the tenant
	scopeReject                              // a scope away from the home tenant is 403
	scopePathMatch                           // header must equal the path tenant (path wins)
	scopePathLifecycle                       // as scopePathMatch; tenant lifecycle routes also act on inactive tenants
)

// pathTenant reports whether the route names its tenant in the URL. The URL
// decides there: a header equal to it selects nothing (no scope authority, no
// lookup), and the route's own permission gate authorises and attributes.
func (k scopeRouteKind) pathTenant() bool {
	return k == scopePathMatch || k == scopePathLifecycle
}

type scopeRoute struct {
	kind     scopeRouteKind
	pathVar  string
	writable bool
}

type scopeRouteKey struct{}

// markRoute is the ONE way a registration marker declares its policy: it
// merges into whatever outer markers already set, and its presence (any
// marker at all) is what makes the route's own policy win over the central
// table's IGNORE rows.
func markRoute(set func(*scopeRoute), next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sr, _ := r.Context().Value(scopeRouteKey{}).(scopeRoute)
		set(&sr)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), scopeRouteKey{}, sr)))
	})
}

// HonourTenantScope declares that a route reads the header on purpose even
// though the central table would ignore its URL group (for example the lead-
// credit balance under /platform/): reads act in the scoped tenant, writes are
// read-only unless the route is also [TenantScopeWritable].
func HonourTenantScope(next http.Handler) http.Handler {
	return markRoute(func(*scopeRoute) {}, next)
}

// TenantScopeWritable opts a route into WRITES under a foreign X-Tenant-Id.
// Every other honoured, non-read route is 403 tenant_scope_read_only when the
// header selects a foreign tenant, so a module's mutation cannot stamp the
// operator's own platform-tenant membership id into another tenant's rows.
// Reserve it for the identity routes the operator scope tree writes (users,
// roles, role permissions, overrides, manager). Wrap OUTSIDE the auth gate.
func TenantScopeWritable(next http.Handler) http.Handler {
	return markRoute(func(r *scopeRoute) { r.writable = true }, next)
}

// RejectTenantScope marks a route as not supporting the X-Tenant-Id operator
// scope: when the header would move the request out of the caller's own
// tenant, the auth gate answers 403 tenant_scope_not_supported instead of
// running the handler. Wrap OUTSIDE the auth middleware:
//
//	mux.Handle(pattern, authn.RejectTenantScope(auth(handler)))
//
// For routes whose effect is bound to the caller's own tenant (wallet debit,
// self-service approval workflows) where acting "as" another tenant would be
// silently wrong. Headers from non-operators are ignored as everywhere else.
func RejectTenantScope(next http.Handler) http.Handler {
	return markRoute(func(r *scopeRoute) { r.kind = scopeReject }, next)
}

// TenantScopeMatchesPath marks a route whose path carries the target tenant
// in pathVar: the path wins, and a header naming a different tenant is 400
// tenant_scope_conflict. ([RequireTenantPermission] applies this itself.)
// Path-tenant routes are writable by definition.
func TenantScopeMatchesPath(pathVar string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return markRoute(func(r *scopeRoute) { r.kind, r.pathVar = scopePathMatch, pathVar }, next)
	}
}

// TenantScopeLifecycle is [TenantScopeMatchesPath] for the tenant lifecycle
// routes (suspend / activate).
func TenantScopeLifecycle(pathVar string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return markRoute(func(r *scopeRoute) { r.kind, r.pathVar = scopePathLifecycle, pathVar }, next)
	}
}

// applyScope runs inside the auth gate once the caller's token and security
// stamp are valid. It returns the request to hand downstream: unchanged when
// there is no (applicable) header, re-bound to the operator's target tenant
// when the scope is accepted. ok=false means a response was written.
func applyScope(w http.ResponseWriter, r *http.Request, c *tokenclaims.Claims) (*http.Request, bool) {
	sr, has := r.Context().Value(scopeRequestKey{}).(*scopeRequest)
	if !has {
		return r, true
	}
	// Idempotent: a nested gate re-binds the caller's own tenant, so re-apply
	// the memoised decision without another lookup or log line.
	if sr.done {
		return withEffectiveScope(r, c, sr.effective), true
	}
	route, marked := r.Context().Value(scopeRouteKey{}).(scopeRoute)
	if sr.tableIgnored && !marked {
		sr.done = true
		return r, true
	}
	if !IsPlatformOperator(c) {
		sr.done = true
		sr.log.DebugContext(r.Context(), "X-Tenant-Id ignored for non-platform caller", "caller_tenant_id", c.TenantID)
		return r, true
	}

	reject := func(status int, code, msg, requested string) (*http.Request, bool) {
		sr.log.WarnContext(r.Context(), "operator tenant scope rejected",
			"scope_mode", "tenant-via-header", "reason", code, "requested_tenant_id", requested,
			"caller_tenant_id", c.TenantID, "operator_person_id", c.Subject,
			"method", r.Method, "path", r.URL.Path)
		writeError(w, status, code, msg)
		return r, false
	}

	hasHeader := anyNonBlank(sr.values)
	var id string
	own := true
	if hasHeader {
		if len(sr.values) > 1 {
			return reject(http.StatusBadRequest, errCodeInvalidTenantScope, "X-Tenant-Id must be supplied at most once", "")
		}
		// No trimming: a padded value is malformed. CanonicalID is the single
		// judge of what a tenant id looks like.
		raw := sr.values[0]
		var ok bool
		id, ok = CanonicalID(raw)
		if !ok {
			return reject(http.StatusBadRequest, errCodeInvalidTenantScope, "X-Tenant-Id must be a tenant UUID", raw)
		}
		own = sameID(id, c.TenantID)

		if ref := preLookupRefusal(r, c, route, id, own); ref != nil {
			return reject(ref.status, ref.code, ref.msg, id)
		}
	}
	if route.kind.pathTenant() {
		// A path-tenant route (a header, if any, equals the URL tenant, checked above): nothing
		// to select. The route's own gate decides and attributes ([RequireTenantPermission]
		// re-binds the path tenant, [RequirePlatformGate] stamps the operator). A foreign
		// company reached through the URL is still entered: it needs the same reason and
		// leaves the same access row as the header door (ADR 0076 P3, P4; review G4 I-1).
		return pathTenantAccess(r, c, sr, route, reject)
	}
	if own {
		// Acting in the home tenant: nothing to select.
		sr.done = true
		return r, true
	}

	// Entering a foreign company needs a reason (ADR 0076 P3). Asked before the lookup, like the
	// refusals above, so an unknown company and a real one answer alike.
	reason, reasonOK := scopeReason(r)
	if !reasonOK {
		return reject(http.StatusBadRequest, errCodeTenantScopeReason, scopeReasonMsg, id)
	}
	if sr.stepUp.refuses(r.Context(), c) {
		return reject(http.StatusForbidden, errCodeStepUpRequired, stepUpMsg, id)
	}

	state, err := sr.lookup(r.Context(), id)
	if err != nil {
		sr.log.ErrorContext(r.Context(), "tenant scope lookup failed", "err", err)
		writeError(w, http.StatusInternalServerError, errCodeInternal, "internal error")
		return r, false
	}
	switch {
	case state == TenantScopeUnknown:
		return reject(http.StatusNotFound, errCodeTenantScopeNotFound, "X-Tenant-Id does not name an active tenant", id)
	case state == TenantScopeInactive && !isReadMethod(r.Method) && route.kind == scopeHonour:
		return reject(http.StatusConflict, errCodeTenantNotActive, "the scoped tenant is not active (suspended or pending)", id)
	}

	sr.log.InfoContext(r.Context(), "operator tenant scope",
		"scope_mode", "tenant-via-header", "effective_tenant_id", id,
		"caller_tenant_id", c.TenantID, "operator_person_id", c.Subject,
		"method", r.Method, "path", r.URL.Path)
	sr.done, sr.effective = true, id
	sr.access = &ScopeAccess{
		OperatorPersonID: c.Subject, TenantID: id, Method: r.Method, Route: cmp.Or(r.Pattern, r.URL.Path),
		PathIDs: pathIDsOf(r), Reason: reason, Door: ScopeActReason,
	}
	return withEffectiveScope(r, c, id), true
}

const scopeReasonMsg = "X-Tenant-Scope-Reason is required to enter another company: a reason of 1 to 500 characters"

// scopeReason reads the reason header: trimmed, 1 to [MaxScopeReasonLen] characters, and free of
// control, format and other refused characters, because it is stored verbatim in the access trail.
func scopeReason(r *http.Request) (string, bool) {
	reason := strings.TrimSpace(r.Header.Get(TenantScopeReasonHeader))
	if reason == "" || utf8.RuneCountInString(reason) > MaxScopeReasonLen || !humantext.Valid(reason) {
		return "", false
	}
	return reason, true
}

// pathTenantAccess is the path door of the platform-access trail: an operator whose URL names a
// company other than their own needs a reason and leaves one [ScopeAccess] record. Everyone else
// (the company's own people, the operator in their own company, an unreadable path value that the
// route's own gate refuses) passes untouched.
func pathTenantAccess(
	r *http.Request, c *tokenclaims.Claims, sr *scopeRequest, route scopeRoute,
	reject func(status int, code, msg, requested string) (*http.Request, bool),
) (*http.Request, bool) {
	pathID, ok := CanonicalID(r.PathValue(route.pathVar))
	if !ok || sameID(pathID, c.TenantID) {
		sr.done = true
		return r, true
	}
	reason, reasonOK := scopeReason(r)
	if !reasonOK {
		return reject(http.StatusBadRequest, errCodeTenantScopeReason, scopeReasonMsg, pathID)
	}
	if sr.stepUp.refuses(r.Context(), c) {
		return reject(http.StatusForbidden, errCodeStepUpRequired, stepUpMsg, pathID)
	}
	sr.done = true
	sr.log.InfoContext(r.Context(), "operator tenant scope",
		"scope_mode", "tenant-via-path", "effective_tenant_id", pathID,
		"caller_tenant_id", c.TenantID, "operator_person_id", c.Subject,
		"method", r.Method, "path", r.URL.Path)
	sr.access = &ScopeAccess{
		OperatorPersonID: c.Subject, TenantID: pathID, Method: r.Method, Route: cmp.Or(r.Pattern, r.URL.Path),
		PathIDs: pathIDsOf(r), Reason: reason, Door: ScopeActReasonPath,
	}
	return r, true
}

type scopeRefusal struct {
	status    int
	code, msg string
}

// preLookupRefusal holds every refusal that is decided from the route policy
// and the caller alone, BEFORE any tenant lookup, so the answer is identical
// for existing, unknown and inactive tenants (no enumeration oracle).
func preLookupRefusal(r *http.Request, c *tokenclaims.Claims, route scopeRoute, id string, own bool) *scopeRefusal {
	switch route.kind {
	case scopeReject:
		if !own {
			return &scopeRefusal{http.StatusForbidden, errCodeTenantScopeNotSupported, "X-Tenant-Id is not supported on this route"}
		}
	case scopePathMatch, scopePathLifecycle:
		if pathTenant, ok := CanonicalID(r.PathValue(route.pathVar)); ok && pathTenant != id {
			return &scopeRefusal{http.StatusBadRequest, errCodeTenantScopeConflict, "X-Tenant-Id conflicts with the tenant in the URL"}
		}
	case scopeHonour:
	}
	if own || route.kind.pathTenant() {
		return nil
	}
	// Selecting a foreign tenant is itself an authority: platform-tenant
	// membership proves nothing.
	if !CanActAcrossTenants(c) {
		return &scopeRefusal{http.StatusForbidden, errCodeTenantScopeForbidden, "X-Tenant-Id requires platform tenant scope authority"}
	}
	// Writes under a foreign scope are opt-in: the operator's own membership
	// id would otherwise be stamped into the scoped tenant's rows.
	if route.kind == scopeHonour && !route.writable && !isReadMethod(r.Method) {
		return &scopeRefusal{http.StatusForbidden, errCodeTenantScopeReadOnly, "this route is read-only under X-Tenant-Id"}
	}
	return nil
}

// withEffectiveScope binds the operator's accepted target tenant and the
// durable act claim onto r. effective "" means no scope was applied.
func withEffectiveScope(r *http.Request, c *tokenclaims.Claims, effective string) *http.Request {
	if effective == "" {
		return r
	}
	ctx := tenancy.WithID(r.Context(), tenancy.ID(effective))
	ctx = actclaim.WithContext(ctx, actclaim.Claim{OperatorID: c.Subject, Reason: ScopeActReason})
	noteActor(ctx)
	return r.WithContext(ctx)
}

// CanActAcrossTenants is THE operator-reach predicate: a super user, or a
// slug-anchored, non-impersonation platform operator holding
// platform.tenants.view (platform-reserved, so a tenant principal never
// satisfies it whatever its claims say). Platform-tenant membership alone is
// not authority. It decides who may select a foreign tenant through
// X-Tenant-Id, who may look up tenants other than their own, and who is not
// narrowed to their own caseload when reading another tenant's data.
func CanActAcrossTenants(c *tokenclaims.Claims) bool {
	return c != nil && satisfiesIn(c, tenancy.ID(c.TenantID), permission.IdentityPermissions.Platform.TenantsView)
}

func isReadMethod(m string) bool { return m == http.MethodGet || m == http.MethodHead }

// impersonatedTenantActive answers whether the company an impersonation token writes
// into is still active, and writes the refusal itself when it is not (review G2c N1).
// A session opened before the company was suspended writes with tenant-admin authority,
// so its writes are refused like an operator's X-Tenant-Id write to that company (409
// tenant_not_active); its reads stay open so the operator can see what happened. It
// asks the same lookup the header scope uses, and only on a non-read request carrying
// an act claim, so every other request pays nothing. It fails closed: no lookup on the
// request (TenantScope not wrapped around the mux) or an unreadable status is a refusal.
func impersonatedTenantActive(w http.ResponseWriter, r *http.Request, c *tokenclaims.Claims) bool {
	lookup, ok := r.Context().Value(tenantLookupKey{}).(TenantLookupFunc)
	if !ok {
		writeError(w, http.StatusInternalServerError, errCodeInternal, "tenant status unavailable")
		return false
	}
	state, err := lookup(r.Context(), strings.TrimSpace(c.TenantID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, errCodeInternal, "tenant status unavailable")
		return false
	}
	if state != TenantScopeActive {
		writeError(w, http.StatusConflict, errCodeTenantNotActive, "the company is not active (suspended or pending)")
		return false
	}
	return true
}

// EffectiveTenantID returns the tenant the request acts in: the one bound on
// ctx by the auth gate (the caller's own tenant, or the validated operator
// header scope) or re-bound by a path gate. Handlers that need the tenant id
// MUST use this (or tenancy.FromContext), never claims.TenantID, so header-
// scoped operators act in the tenant they selected. It fails closed: with no
// tenant bound (a wiring bug: every authenticated route binds one) it returns
// ("", false) and callers answer 401/500 rather than guessing from claims.
func EffectiveTenantID(ctx context.Context) (string, bool) {
	if id, ok := tenancy.FromContext(ctx); ok && !id.IsZero() {
		return id.String(), true
	}
	return "", false
}

// ActorMembershipID returns the caller's membership id for audit columns that
// record WHICH MEMBER of the effective tenant acted, or "" when the request is
// operator-scoped into a foreign tenant: the operator's membership lives in the
// platform tenant, so it is not a member of the scoped tenant and recording it
// there would name someone who does not belong to that tenant's people. (The
// identity tables enforce this with a (membership_id, tenant_id) composite FK;
// module tables carry no such FK, so for them the reason is semantic, not a
// constraint.) Durable provenance for scoped writes is the act claim
// (act_operator_id on the outbox / audit rows, see [ScopeActReason]) plus the
// "operator tenant scope" INFO log line (ADR 0039, ADR 0056).
//
// This is the ONE actor-membership policy. Modules whose domain requires a
// non-empty actor on every mutation (crm, orders, tasks, dispatch, inventory)
// do not adopt it: their mutations are read-only under a foreign X-Tenant-Id
// instead (see [TenantScopeWritable]), so the operator's id is never stamped.
func ActorMembershipID(ctx context.Context) string {
	c, ok := ClaimsFromContext(ctx)
	if !ok {
		return ""
	}
	// An impersonation token carries a synthetic membership id (the session's),
	// not a row of identity.tenant_memberships: stamping it as a creator would
	// violate the foreign key. The operator is attributed through the act claim
	// (audit), so the creator stays empty exactly as on the scope-header path.
	if c.Act != nil {
		return ""
	}
	if eff, ok := tenancy.FromContext(ctx); ok && !eff.IsZero() && !sameID(c.TenantID, eff.String()) {
		return ""
	}
	return c.MembershipID
}
