package authn

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/actclaim"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// WriteRecord is the edge record of one write: one request with a method other than GET or HEAD that
// a route of the API answered, success or refusal (ADR 0087). It names the request by its route
// pattern and the ids in its path, never the raw path, and holds no body and no header value but the
// X-Command-Id and the scope reason.
type WriteRecord struct {
	Method string
	// Route is the matched pattern ("PATCH /api/v1/leads/{leadId}").
	Route string
	// PathIDs are the path values of that pattern by name.
	PathIDs map[string]string
	Status  int
	// Code is the machine code of a refusal's problem body ("error"); "" on success or when the body
	// carries none.
	Code string
	// CommandID is the request's X-Command-Id when it is a UUID.
	CommandID string
	Duration  time.Duration

	// PersonID is the verified token's subject; "" for a write that needs no session (sign-in,
	// registration, a password-reset request) or whose token did not verify.
	PersonID string
	// MembershipID is the caller's membership in TenantID ([ActorMembershipID]): "" when anonymous,
	// operator-scoped into a foreign company or impersonating.
	MembershipID string
	// TenantID is the company the request acted in (the effective tenant).
	TenantID    string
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
}

// WriteRecorder persists one [WriteRecord] after the response was written. It must not fail the
// request: a failed write is the recorder's to log and count.
type WriteRecorder func(ctx context.Context, w WriteRecord)

// writeAudit is what [AuditWrites] stashes on ctx: the auth gates fill in who acted ([noteActor]) as
// they bind the caller, the company and the act claim, the last binding winning.
type writeAudit struct {
	actor boundActor
}

type boundActor struct {
	personID, membershipID, tenantID string
	superUser, platform              bool
	act                              actclaim.Claim
}

type writeAuditKey struct{}

// noteActor records on the request's write audit (if any) the caller the gates have bound on ctx so
// far. Every binding site of authn calls it (RequireAuth, the operator scope, the path re-bind and the
// platform attribution), so the record names the caller, company and act claim the handler saw.
func noteActor(ctx context.Context) {
	wa, ok := ctx.Value(writeAuditKey{}).(*writeAudit)
	if !ok {
		return
	}
	c, ok := ClaimsFromContext(ctx)
	if !ok {
		return
	}
	a := boundActor{personID: c.Subject, membershipID: ActorMembershipID(ctx), superUser: c.IsSuperUser, platform: c.IsPlatform}
	if id, ok := tenancy.FromContext(ctx); ok {
		a.tenantID = id.String()
	}
	a.act, _ = actclaim.FromContext(ctx)
	wa.actor = a
}

// AuditWrites is the API's one write audit (ADR 0087): it hands every write a route answered to rec,
// once, after the response, with its duration on now. Reads (GET, HEAD) are the operator scope's to
// record ([WithScopeAccessRecorder]); a request no route matched is not a write of the API. Wrap the
// mux directly, inside [TenantScope]: the scope decides whether a write entered a foreign company and
// with what reason, and the record carries both.
//
// A handler that panics is recorded as 500 and the panic goes on to the recover layer.
func AuditWrites(rec WriteRecorder, now func() time.Time) func(http.Handler) http.Handler {
	if rec == nil || now == nil {
		panic("authn: AuditWrites recorder and clock required")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isReadMethod(r.Method) {
				next.ServeHTTP(w, r)
				return
			}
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
				if routed.Pattern != "" {
					// the response is out; the record must not die with a canceled request
					rec(context.WithoutCancel(r.Context()), writeRecordOf(routed, aw, wa, now().Sub(started)))
				}
				if p != nil {
					panic(p)
				}
			}()
			next.ServeHTTP(aw, routed)
		})
	}
}

func writeRecordOf(r *http.Request, aw *auditResponseWriter, wa *writeAudit, d time.Duration) WriteRecord {
	a := wa.actor
	out := WriteRecord{
		Method: r.Method, Route: r.Pattern, PathIDs: pathIDsOf(r), Status: aw.status, Code: aw.code(),
		CommandID: commandIDOf(r), Duration: d,
		PersonID: a.personID, MembershipID: a.membershipID, TenantID: a.tenantID, IsSuperUser: a.superUser, IsPlatform: a.platform,
		ActOperatorID: a.act.OperatorID, ActSessionID: a.act.SessionID, ActReason: a.act.Reason,
	}
	if sr, ok := r.Context().Value(scopeRequestKey{}).(*scopeRequest); ok && sr.access != nil {
		// the company entered, also on a path-door route whose gate keeps the operator's own tenant bound
		out.Scoped, out.ScopeReason, out.TenantID = true, sr.access.Reason, sr.access.TenantID
	}
	return out
}

// commandIDOf is the request's X-Command-Id when it is one UUID, canonical; "" otherwise.
func commandIDOf(r *http.Request) string {
	values := r.Header.Values(idempotency.CommandIDHeader)
	if len(values) != 1 {
		return ""
	}
	id, err := uuid.Parse(values[0])
	if err != nil {
		return ""
	}
	return id.String()
}

// maxProblemBytes bounds the refusal body kept to read its code: a problem is small, and a larger
// refusal keeps no code rather than costing memory.
const maxProblemBytes = 4 << 10

// machineCodeRE is what a problem's machine code looks like; anything else is not kept.
var machineCodeRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// auditResponseWriter remembers the status a handler wrote and, for a refusal, the head of its body,
// which is read for the problem's code and nothing else.
type auditResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	refusal     bytes.Buffer
	overflow    bool
}

func (w *auditResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status, w.wroteHeader = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *auditResponseWriter) Write(b []byte) (int, error) {
	w.wroteHeader = true
	if w.status >= http.StatusBadRequest && !w.overflow {
		if w.refusal.Len()+len(b) > maxProblemBytes {
			w.overflow = true
		} else {
			w.refusal.Write(b)
		}
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the real writer (flush, deadlines).
func (w *auditResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush keeps http.Flusher working for streaming handlers.
func (w *auditResponseWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

// code is the refusal's machine code (the problem's "error" member), "" when there is none.
func (w *auditResponseWriter) code() string {
	if w.status < http.StatusBadRequest || w.overflow || w.refusal.Len() == 0 {
		return ""
	}
	var p struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(w.refusal.Bytes(), &p) != nil || !machineCodeRE.MatchString(p.Error) {
		return ""
	}
	return p.Error
}
