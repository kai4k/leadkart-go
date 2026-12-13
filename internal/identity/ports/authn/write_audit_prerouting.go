package authn

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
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

// RefusalRowsPerMinute is how many refused-before-routing rows one person may leave per
// [refusalWindow] (review AUD N-1). Past it the rows are suppressed and counted, and one summary row
// names how many were.
const RefusalRowsPerMinute = 10

// refusalWindow is the span RefusalRowsPerMinute is counted over.
const refusalWindow = time.Minute

// RefusalAuditConcurrency is how many refused-before-routing rows may be written at once (review AUD
// N-1): the stage that runs before every limiter never holds more than this many pool connections. A
// refusal that finds no free slot is counted and not written; it never waits.
const RefusalAuditConcurrency = 4

// Why a verified caller's refused write left no row.
const (
	// RefusalSuppressedBudget: the person spent RefusalRowsPerMinute this window.
	RefusalSuppressedBudget = "budget"
	// RefusalSuppressedBusy: RefusalAuditConcurrency rows were already being written.
	RefusalSuppressedBusy = "busy"
)

// RefusalAuditConfig wires [AuditRefusalsBeforeRouting]. Every member is required.
type RefusalAuditConfig struct {
	// Verifier checks the bearer's signature and expiry.
	Verifier Verifier
	// Stamps judges whether the verified caller is still current (stamp, session, impersonation
	// session), from the same cache the auth gate reads: a revoked, suspended or signed-out caller is
	// anonymous here.
	Stamps StampValidator
	// RouteOf is the live mux's matching.
	RouteOf RouteOf
	// Record writes a row.
	Record WriteRecorder
	// Anonymous counts a refused write with no current caller, by status.
	Anonymous func(ctx context.Context, status int)
	// Suppressed counts a verified caller's refused write left without a row, by reason
	// ([RefusalSuppressedBudget], [RefusalSuppressedBusy]).
	Suppressed func(ctx context.Context, reason string)
	// Now is the clock of the durations and the budget windows.
	Now func() time.Time
}

// AuditRefusalsBeforeRouting records the writes the public chain refuses before they reach the API's
// mux (review AUD I-2, ADR 0087 decision 5): a per-member or per-account 429, a misused idempotency
// key (an X-Command-Id reused with another body, or malformed), an unreadable query. A refusal whose
// bearer token verifies and whose caller is still current is one write row like any other (the route
// it was for, its status and code, the caller the token names, with stage "before_routing").
//
// The stage sits before every limiter, so it is bounded itself (review AUD N-1): each person leaves at
// most [RefusalRowsPerMinute] rows a window, the rest counted as suppressed and named by one summary
// row (the window's last refusal with the suppressed count) written when the window has closed, at
// the next refusal that finds it closed; at most [RefusalAuditConcurrency] rows are written at once,
// and a refusal that finds no free slot is counted and dropped, never waits.
//
// The deliberate exception (ADR 0087 decision 5): a refused write with no current caller (the
// anonymous per-address 429 above all, a revoked or suspended person's token) leaves NO row, so a
// flood cannot turn the audit table into its target; it is counted by Anonymous instead. A request
// that names no route of the API is not a write of the API either way. Install it before the
// limiters and idempotency.
func AuditRefusalsBeforeRouting(cfg RefusalAuditConfig) func(http.Handler) http.Handler {
	if cfg.Verifier == nil || cfg.Stamps == nil || cfg.RouteOf == nil || cfg.Record == nil || cfg.Anonymous == nil ||
		cfg.Suppressed == nil || cfg.Now == nil {
		panic("authn: AuditRefusalsBeforeRouting verifier, stamps, routes, recorder, counters and clock required")
	}
	budget := &refusalBudget{limit: RefusalRowsPerMinute, window: refusalWindow, people: map[string]*personRefusals{}}
	slots := make(chan struct{}, RefusalAuditConcurrency) // arch-test:bounded-justified — the named cap, 4
	write := func(ctx context.Context, wr WriteRecord, fresh func() bool) {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			cfg.Suppressed(ctx, RefusalSuppressedBusy)
			return
		}
		if fresh != nil && !fresh() {
			cfg.Anonymous(ctx, wr.Status)
			return
		}
		record(ctx, func(ctx context.Context) { cfg.Record(ctx, wr) })
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isReadMethod(r.Method) {
				next.ServeHTTP(w, r)
				return
			}
			p := &preRoute{}
			aw := &auditResponseWriter{ResponseWriter: w, status: http.StatusOK}
			started := cfg.Now()
			next.ServeHTTP(aw, r.WithContext(context.WithValue(r.Context(), preRouteKey{}, p)))
			if p.reached || aw.status < http.StatusBadRequest {
				return
			}
			route := cfg.RouteOf(r)
			if route == "" {
				return
			}
			ctx := r.Context()
			wr, claims, ok := verifiedRefusal(cfg.Verifier, r)
			if !ok {
				cfg.Anonymous(ctx, aw.status)
				return
			}
			wr.Method, wr.Route, wr.Status, wr.Code = r.Method, route, aw.status, aw.code()
			wr.CommandID, wr.BeforeRouting = commandIDOf(r), true
			now := cfg.Now()
			wr.Duration = now.Sub(started)
			admitted, summaries := budget.admit(wr.PersonID, wr, now)
			for _, s := range summaries {
				write(ctx, s, nil)
			}
			if !admitted {
				cfg.Suppressed(ctx, RefusalSuppressedBudget)
				return
			}
			write(ctx, wr, func() bool { return callerFreshness(ctx, cfg.Stamps, claims) == callerFresh })
		})
	}
}

// refusalBudget counts each person's refused-before-routing rows per window. Memory is bounded by the
// people refused in one window: closed windows are swept once a window.
type refusalBudget struct {
	mu        sync.Mutex
	limit     int
	window    time.Duration
	people    map[string]*personRefusals
	lastSweep time.Time
}

// personRefusals is one person's window: when it opened, the rows it wrote, and the refusals it
// suppressed with the last of them (the summary row's shape).
type personRefusals struct {
	opened     time.Time
	rows       int
	suppressed int
	last       WriteRecord
}

// summary is the row naming a closed window's suppressed refusals: its last one, with the count.
func (p *personRefusals) summary() (WriteRecord, bool) {
	if p.suppressed == 0 {
		return WriteRecord{}, false
	}
	s := p.last
	s.Suppressed = p.suppressed
	return s, true
}

// admit reports whether person may leave the row wr now, and hands back the summary rows of the
// windows that have closed (this person's, and anyone's once a window).
func (b *refusalBudget) admit(person string, wr WriteRecord, now time.Time) (bool, []WriteRecord) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var summaries []WriteRecord
	closed := func(p *personRefusals) bool { return !now.Before(p.opened.Add(b.window)) }
	if !now.Before(b.lastSweep.Add(b.window)) {
		for id, p := range b.people {
			if closed(p) {
				if s, ok := p.summary(); ok {
					summaries = append(summaries, s)
				}
				delete(b.people, id)
			}
		}
		b.lastSweep = now
	}
	p := b.people[person]
	if p != nil && closed(p) {
		if s, ok := p.summary(); ok {
			summaries = append(summaries, s)
		}
		p = nil
	}
	if p == nil {
		p = &personRefusals{opened: now}
		b.people[person] = p
	}
	if p.rows < b.limit {
		p.rows++
		return true, summaries
	}
	p.suppressed++
	p.last = wr
	return false, summaries
}

// verifiedRefusal is the caller of a refused request as its bearer token names it: the person, the
// token's company and membership, the flags and the act chain, and the claims to judge its freshness
// by. false when there is no token or it does not verify.
func verifiedRefusal(verifier Verifier, r *http.Request) (WriteRecord, *jwt.Claims, bool) {
	token := extractBearer(r.Header)
	if token == "" {
		return WriteRecord{}, nil, false
	}
	c, err := verifier.Verify(token)
	if err != nil || c == nil || strings.TrimSpace(c.Subject) == "" {
		return WriteRecord{}, nil, false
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
	return wr, c, true
}
