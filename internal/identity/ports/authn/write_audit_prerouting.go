package authn

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// preRoute is what [AuditRefusalsBeforeRouting] stashes on ctx: whether the request reached the
// API's mux (where [AuditWrites] records it) or was answered before routing.
type preRoute struct{ reached bool }

type preRouteKey struct{}

// markRouted tells an enclosing [AuditRefusalsBeforeRouting] that the write reached the mux: its row is
// [AuditWrites]'.
func markRouted(ctx context.Context) {
	if p, ok := ctx.Value(preRouteKey{}).(*preRoute); ok {
		p.reached = true
	}
}

// RouteOf names the API route pattern a request would be served by ("" when none): the live mux's
// own matching (http.ServeMux.Handler), without serving it.
type RouteOf func(r *http.Request) string

// AuditRefusalsBeforeRouting records the writes the public chain refuses before they reach the API's
// mux (review AUD I-2, ADR 0087 decision 5): a per-member or per-account 429, a misused idempotency
// key (an X-Command-Id reused with another body, or malformed), an unreadable query. A refusal whose
// bearer token verifies is one write row like any other (the route it was for, its status and code,
// the caller the token names, with stage "before_routing"); the caller's security stamp is not
// checked here, the token's signature and expiry are.
//
// The deliberate exception (ADR 0087 decision 5): a refused write with no verifiable caller (the
// anonymous per-address 429 above all) leaves NO row, so a flood cannot turn the audit table into its
// target; it is counted by anonymous instead. A request that names no route of the API is not a write
// of the API either way. Wrap the public chain's limiters and idempotency: install it before them.
func AuditRefusalsBeforeRouting(verifier Verifier, routeOf RouteOf, rec WriteRecorder, anonymous func(ctx context.Context, status int), now func() time.Time) func(http.Handler) http.Handler {
	if verifier == nil || routeOf == nil || rec == nil || anonymous == nil || now == nil {
		panic("authn: AuditRefusalsBeforeRouting verifier, routes, recorder, anonymous counter and clock required")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isReadMethod(r.Method) {
				next.ServeHTTP(w, r)
				return
			}
			p := &preRoute{}
			aw := &auditResponseWriter{ResponseWriter: w, status: http.StatusOK}
			started := now()
			next.ServeHTTP(aw, r.WithContext(context.WithValue(r.Context(), preRouteKey{}, p)))
			if p.reached || aw.status < http.StatusBadRequest {
				return
			}
			route := routeOf(r)
			if route == "" {
				return
			}
			wr, ok := verifiedRefusal(verifier, r)
			if !ok {
				anonymous(r.Context(), aw.status)
				return
			}
			wr.Method, wr.Route, wr.Status, wr.Code = r.Method, route, aw.status, aw.code()
			wr.CommandID, wr.Duration, wr.BeforeRouting = commandIDOf(r), now().Sub(started), true
			record(r.Context(), func(ctx context.Context) { rec(ctx, wr) })
		})
	}
}

// verifiedRefusal is the caller of a refused request as its bearer token names it: the person, the
// token's company and membership, the flags and the act chain. false when there is no token or it
// does not verify.
func verifiedRefusal(verifier Verifier, r *http.Request) (WriteRecord, bool) {
	token := extractBearer(r.Header)
	if token == "" {
		return WriteRecord{}, false
	}
	c, err := verifier.Verify(token)
	if err != nil || c == nil || strings.TrimSpace(c.Subject) == "" {
		return WriteRecord{}, false
	}
	wr := WriteRecord{
		PersonID: c.Subject, TenantID: strings.TrimSpace(c.TenantID), IsSuperUser: c.IsSuperUser, IsPlatform: c.IsPlatform,
	}
	if c.Act != nil {
		wr.ActOperatorID, wr.ActSessionID, wr.ActReason = c.Act.Sub, c.Act.SessionID, c.Act.Reason
		wr.IsSuperUser = wr.IsSuperUser || c.Act.SuperUser
	} else {
		wr.MembershipID = strings.TrimSpace(c.MembershipID)
	}
	return wr, true
}
