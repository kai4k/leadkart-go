package authn

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/actclaim"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// AuditWriteTimeout bounds one audit row (ADR 0087 decision 4): the edge write audit and the
// platform-access trail write their row synchronously once the handler returned and before the
// response is flushed, so a stalled audit table must not hold the answer longer than this. A row
// not written in time is a failed row (logged at ERROR and counted); the answer stands.
const AuditWriteTimeout = 2 * time.Second

// WriteRecord is the edge record of one write or export: one request with a method other than GET or
// HEAD, or one to an export route ([IsExportRoute]), that a route of the API answered, success or
// refusal (ADR 0087, ADR 0092), except the listed read-only routes ([UnauditedReadOnlyRoutes]). It
// names the request by its route pattern and the ids in its path,
// never the raw path, and holds no body and no header value but the X-Command-Id and the scope reason.
type WriteRecord struct {
	Method string
	// Route is the matched pattern ("PATCH /api/v1/leads/{leadId}").
	Route string
	// PathIDs are the path values of that pattern by name: a canonical UUID, or a bounded
	// "invalid:..." placeholder for anything else ([recordedPathValue]).
	PathIDs map[string]string
	Status  int
	// Code is the machine code of a refusal's problem body ("error"); "" on success or when the body
	// carries none.
	Code string
	// CommandID is the request's X-Command-Id when it is one canonical UUID. Client-supplied: a
	// correlation hint, not attribution.
	CommandID string
	Duration  time.Duration

	// PersonID is the verified token's subject; "" for a write that needs no session (sign-in,
	// refresh, logout, the company choice) or whose token did not verify.
	PersonID string
	// MembershipID is the caller's membership in TenantID ([ActorMembershipID]): "" when anonymous,
	// operator-scoped into a foreign company or impersonating.
	MembershipID string
	// OperatorMembershipID is, on a foreign-scope write, the operator's own membership (in the
	// platform company), which the token carries; never a membership of TenantID.
	OperatorMembershipID string
	// TenantID is the company the request acted in (the effective tenant).
	TenantID string
	// IsSuperUser is the token's flag, or, inside an impersonation session (whose token is
	// downgraded), the operator's own flag carried in the act claim.
	IsSuperUser bool
	IsPlatform  bool

	// The act chain (RFC 8693, ADR 0045/0056): the operator behind an impersonation session, a
	// foreign-company scope or a platform route, the session, and the act reason.
	ActOperatorID string
	ActSessionID  string
	ActReason     string

	// Scoped is true when the write entered a foreign company through the operator scope (the
	// X-Tenant-Id or the path door, ADR 0076 P3); ScopeReason is the reason the operator gave.
	Scoped      bool
	ScopeReason string

	// IsExport is true for a request to an export route; Export is what is known of its file.
	IsExport bool
	Export   *ExportRecord

	// Targets are the ids the handler vetted and named ([NoteWriteTarget]), by [WriteTarget] name.
	Targets map[string]string

	// BeforeRouting is true for a write the public chain refused before it reached the mux (a
	// verified caller's 429, a misused idempotency key; [AuditRefusalsBeforeRouting]): it has no
	// path ids and no scope.
	BeforeRouting bool
	// Suppressed, on a before-routing summary row, is how many more of this caller's refused writes the
	// window left without a row ([RefusalRowsPerMinute]); the row is the last of them.
	Suppressed int
	// SummaryWindow, on a before-routing summary row, is when its window opened. With PersonID it names
	// the row: a summary sent again after an ambiguous write is the same row (review AUD N3-1).
	SummaryWindow time.Time
	// OccurredAt, on a summary row, is its window's last refusal (review AUD N3-3). Zero on every other
	// row: the writer stamps the time it writes.
	OccurredAt time.Time
}

// WriteRecorder persists one [WriteRecord] once the handler returned, under a deadline of
// [AuditWriteTimeout]. It must not fail the request: a failed write is the recorder's to log and
// count.
type WriteRecorder func(ctx context.Context, w WriteRecord)

// WriteTarget names an id a handler may add to its write record: a closed set, never a body field.
type WriteTarget string

// The ids a handler may name on its write record.
const (
	// WriteTargetSession is an impersonation session the write opened or ended.
	WriteTargetSession WriteTarget = "session_id"
	// WriteTargetTenant is the company the write acted on when the route does not name it (an
	// impersonation session's company).
	WriteTargetTenant WriteTarget = "target_tenant_id"
)

var writeTargets = map[WriteTarget]bool{WriteTargetSession: true, WriteTargetTenant: true}

// NoteWriteTarget adds an id the handler vetted (it parsed it, resolved it or created it) to the
// request's write record (ADR 0087): the session an impersonation write opened, its company. Only a
// [WriteTarget] of the closed set and a UUID are kept; outside a write the call does nothing.
func NoteWriteTarget(ctx context.Context, t WriteTarget, id string) {
	wa, ok := ctx.Value(writeAuditKey{}).(*writeAudit)
	if !ok || !writeTargets[t] {
		return
	}
	canonical, ok := CanonicalID(id)
	if !ok {
		return
	}
	if wa.targets == nil {
		wa.targets = map[string]string{}
	}
	wa.targets[string(t)] = canonical
}

// writeAudit is what [AuditWrites] stashes on ctx: the auth gates fill in who acted ([noteActor]) as
// they bind the caller, the company and the act claim, the last binding winning; the handler may name
// the ids it vetted ([NoteWriteTarget]).
type writeAudit struct {
	actor   boundActor
	targets map[string]string
	export  *ExportRecord
}

type boundActor struct {
	personID, membershipID, tokenMembershipID, tenantID string
	superUser, platform                                 bool
	act                                                 actclaim.Claim
}

type writeAuditKey struct{}

// noteActor records on the request's write audit (if any) the caller the gates have bound on ctx so
// far. Every binding site of authn calls it (RequireAuth, the operator scope, the path re-bind and the
// platform attribution; TestArch_AuthnBindingSitesNoteTheActor), so the record names the caller,
// company and act claim the handler saw.
func noteActor(ctx context.Context) {
	wa, ok := ctx.Value(writeAuditKey{}).(*writeAudit)
	if !ok {
		return
	}
	c, ok := ClaimsFromContext(ctx)
	if !ok {
		return
	}
	a := boundActor{
		personID: c.Subject, membershipID: ActorMembershipID(ctx), tokenMembershipID: c.MembershipID,
		superUser: c.IsSuperUser, platform: c.IsPlatform,
	}
	if id, ok := tenancy.FromContext(ctx); ok {
		a.tenantID = id.String()
	}
	a.act, _ = actclaim.FromContext(ctx)
	// an impersonation token is downgraded; the operator's own flag rides in the act claim
	a.superUser = a.superUser || a.act.SuperUser
	wa.actor = a
}

// AuditWrites is the API's one write audit (ADR 0087): it hands every write a route answered to rec,
// once, when the handler returned and before the response is flushed, under a deadline of
// [AuditWriteTimeout], with its duration on now. Reads (GET, HEAD) are the operator scope's to record
// ([WithScopeAccessRecorder]); a request no route matched is not a write of the API. Wrap the mux
// directly, inside [TenantScope]: the scope decides whether a write entered a foreign company and
// with what reason, and the record carries both.
//
// The listed read-only POSTs ([UnauditedReadOnlyRoutes]) leave no record.
//
// A handler that panics is recorded as 500 and the panic goes on to the recover layer.
func AuditWrites(rec WriteRecorder, now func() time.Time) func(http.Handler) http.Handler {
	if rec == nil || now == nil {
		panic("authn: AuditWrites recorder and clock required")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isReadMethod(r.Method) && !mayBeExport(r) {
				next.ServeHTTP(w, r)
				return
			}
			markRouted(r.Context())
			wa := &writeAudit{}
			routed := r.WithContext(context.WithValue(r.Context(), writeAuditKey{}, wa))
			aw := &auditResponseWriter{ResponseWriter: w, status: http.StatusOK}
			started := now()
			defer func() {
				p := recover()
				if p != nil && !aw.wroteHeader {
					aw.status = http.StatusInternalServerError
				}
				// The mux sets the pattern on the request it routes; none means no route matched.
				if isAudited(r.Method, routed.Pattern) {
					record(r.Context(), func(ctx context.Context) { rec(ctx, writeRecordOf(routed, aw, wa, now().Sub(started))) })
				}
				if p != nil {
					panic(p)
				}
			}()
			next.ServeHTTP(aw, routed)
		})
	}
}

// isAudited reports whether a request served by the route pattern leaves a row: every write but the
// listed read-only ones ([unauditedReadOnlyRoutes]), and every export. No pattern means no route matched.
func isAudited(method, pattern string) bool {
	if pattern == "" || isUnauditedReadOnly(pattern) {
		return false
	}
	return !isReadMethod(method) || IsExportRoute(pattern)
}

// record runs one recorder: detached from the request's cancellation (the client may be gone; the
// row is still owed) and bounded by [AuditWriteTimeout].
func record(parent context.Context, fn func(ctx context.Context)) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), AuditWriteTimeout)
	defer cancel()
	fn(ctx)
}

func writeRecordOf(r *http.Request, aw *auditResponseWriter, wa *writeAudit, d time.Duration) WriteRecord {
	a := wa.actor
	out := WriteRecord{
		Method: r.Method, Route: r.Pattern, PathIDs: pathIDsOf(r), Status: aw.status, Code: aw.code(),
		CommandID: commandIDOf(r), Duration: d,
		PersonID: a.personID, MembershipID: a.membershipID, TenantID: a.tenantID, IsSuperUser: a.superUser, IsPlatform: a.platform,
		ActOperatorID: a.act.OperatorID, ActSessionID: a.act.SessionID, ActReason: a.act.Reason,
		Targets: wa.targets,
	}
	if IsExportRoute(r.Pattern) {
		out.IsExport, out.Export = true, wa.export
		if out.Export == nil {
			out.Export = askedExport(r)
		}
	}
	if sr, ok := r.Context().Value(scopeRequestKey{}).(*scopeRequest); ok && sr.access != nil {
		// The company entered, also on a path-door route whose gate keeps the operator's own tenant
		// bound (suspend, activate): the row pairs that company with the operator (their own
		// membership named as theirs, never as one of the company's) and the door's act reason.
		out.Scoped, out.ScopeReason, out.TenantID = true, sr.access.Reason, sr.access.TenantID
		out.MembershipID, out.OperatorMembershipID = "", a.tokenMembershipID
		out.ActOperatorID, out.ActReason = sr.access.OperatorPersonID, sr.access.Door
	}
	return out
}

// commandIDOf is the request's X-Command-Id when it is one UUID in its canonical 36-character form;
// "" otherwise (a braced, URN or hex form is not kept).
func commandIDOf(r *http.Request) string {
	values := r.Header.Values(idempotency.CommandIDHeader)
	if len(values) != 1 || len(values[0]) != canonicalUUIDLen {
		return ""
	}
	id, ok := CanonicalID(values[0])
	if !ok {
		return ""
	}
	return id
}

const canonicalUUIDLen = 36

// maxProblemBytes bounds the head of a refusal's body kept to read its code: a problem writes its
// "error" member first, so a larger refusal keeps its code from the head.
const maxProblemBytes = 4 << 10

// maxCodeBytes bounds a kept machine code.
const maxCodeBytes = 64

// machineCodeRE is what a problem's machine code looks like ("lead_not_found", "idempotency.key_reuse"),
// at most maxCodeBytes long; anything else is not kept.
var machineCodeRE = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

// auditResponseWriter remembers the status a handler wrote and, for a refusal, the head of its body,
// which is read for the problem's code and nothing else.
type auditResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	refusal     bytes.Buffer
}

func (w *auditResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status, w.wroteHeader = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *auditResponseWriter) Write(b []byte) (int, error) {
	w.wroteHeader = true
	if room := maxProblemBytes - w.refusal.Len(); w.status >= http.StatusBadRequest && room > 0 {
		w.refusal.Write(b[:min(room, len(b))])
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the real writer (flush, deadlines).
func (w *auditResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush keeps http.Flusher working for streaming handlers.
func (w *auditResponseWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

// code is the refusal's machine code (the problem's "error" member), "" when there is none. The kept
// head is read member by member, so a body cut at [maxProblemBytes] still yields a code that comes
// before the cut; a member the head does not hold whole ends the search.
func (w *auditResponseWriter) code() string {
	if w.status < http.StatusBadRequest || w.refusal.Len() == 0 {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(w.refusal.Bytes()))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return ""
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return ""
		}
		if key == "error" {
			var code string
			if dec.Decode(&code) != nil || len(code) > maxCodeBytes || !machineCodeRE.MatchString(code) {
				return ""
			}
			return code
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return ""
		}
	}
	return ""
}

// maxInvalidPathRunes bounds what a recorded non-id path value keeps of itself.
const maxInvalidPathRunes = 8

// recordedPathValue is what the audit keeps of one path value (review AUD M-4): every wildcard of the
// API is an id, so a UUID is kept canonical and anything else (junk, a client's string, possibly PII,
// as long as the header limit) as "invalid:" and at most [maxInvalidPathRunes] of its runes, each
// outside [A-Za-z0-9_-] replaced by "_".
func recordedPathValue(v string) string {
	if id, ok := CanonicalID(v); ok {
		return id
	}
	var b strings.Builder
	b.WriteString("invalid:")
	n := 0
	for _, r := range v {
		if n == maxInvalidPathRunes {
			break
		}
		if !pathSafeRune(r) {
			r = '_'
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// pathSafeRune reports whether r is kept as itself in a recorded invalid path value: [A-Za-z0-9_-].
func pathSafeRune(r rune) bool {
	return r == '-' || r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}
