package authn

import (
	"context"
	"net/http"
	"slices"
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

// SummaryRecorder writes the summary rows of the closed windows in ONE statement and answers its
// error. An error may hide a committed write (a deadline that cancels the client after COMMIT): the
// rows are then sent again, unchanged, at the next sweep, so a re-sent row must be a no-op. Each row is
// named by its person and window (WriteRecord.PersonID, SummaryWindow) for that (review AUD N3-1).
type SummaryRecorder func(ctx context.Context, rows []WriteRecord) error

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
	// RecordSummaries writes a sweep's summary rows, all in one statement (review AUD N2-3).
	RecordSummaries SummaryRecorder
	// Anonymous counts a refused write with no current caller, by status.
	Anonymous func(ctx context.Context, status int)
	// Suppressed counts a verified caller's refused write left without a row, by reason
	// ([RefusalSuppressedBudget], [RefusalSuppressedBusy]).
	Suppressed func(ctx context.Context, reason string)
	// SummariesDeferred counts the summary rows a failed sweep carried to the next one, each row once
	// however often it is retried.
	SummariesDeferred func(ctx context.Context, rows int)
	// Now is the clock of the durations and the budget windows.
	Now func() time.Time
}

// complete reports whether every member is set.
func (cfg RefusalAuditConfig) complete() bool {
	return cfg.Verifier != nil && cfg.Stamps != nil && cfg.RouteOf != nil && cfg.Record != nil && cfg.RecordSummaries != nil &&
		cfg.Anonymous != nil && cfg.Suppressed != nil && cfg.SummariesDeferred != nil && cfg.Now != nil
}

// AuditRefusalsBeforeRouting records the writes the public chain refuses before they reach the API's
// mux (review AUD I-2, ADR 0087 decision 5): a per-member or per-account 429, a misused idempotency
// key (an X-Command-Id reused with another body, or malformed), an unreadable query. A refusal whose
// bearer token verifies and whose caller is still current is one write row like any other (the route
// it was for, its status and code, the caller the token names, with stage "before_routing").
//
// The stage sits before every limiter, so it is bounded itself (review AUD N-1, N2-1..N2-3): at most
// [RefusalAuditConcurrency] refusals are judged and written at once, and one that finds no free slot is
// counted and dropped, never waits. In its slot the caller's freshness is judged first: a caller no
// longer current never reaches the budget. Each current person leaves at most [RefusalRowsPerMinute]
// rows a window, the rest counted as suppressed. A closed window's suppressed refusals become ONE
// summary row (the window's last refusal with the count, and no request's correlation: it is the
// stage's own row), written by the sweep that runs once a window, with every other closed window's
// summary, in one statement under one [AuditWriteTimeout]. A summary is never dropped: a sweep that
// fails, or does not run, leaves it for the next.
//
// The deliberate exception (ADR 0087 decision 5): a refused write with no current caller (the
// anonymous per-address 429 above all, a revoked or suspended person's token) leaves NO row, so a
// flood cannot turn the audit table into its target; it is counted by Anonymous instead. A request
// that names no route of the API is not a write of the API either way. Install it before the
// limiters and idempotency.
func AuditRefusalsBeforeRouting(cfg RefusalAuditConfig) func(http.Handler) http.Handler {
	if !cfg.complete() {
		panic("authn: AuditRefusalsBeforeRouting verifier, stamps, routes, recorders, counters and clock required")
	}
	budget := &refusalBudget{limit: RefusalRowsPerMinute, window: refusalWindow, people: map[string]*personRefusals{}, pending: map[summaryKey]pendingSummary{}}
	slots := make(chan struct{}, RefusalAuditConcurrency) // arch-test:bounded-justified — the named cap, 4
	audit := func(ctx context.Context, wr WriteRecord, claims *jwt.Claims, now time.Time) {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			cfg.Suppressed(ctx, RefusalSuppressedBusy)
			return
		}
		if callerFreshness(ctx, cfg.Stamps, claims) != callerFresh {
			cfg.Anonymous(ctx, wr.Status) // never reaches the budget, never a summary (review AUD N2-1)
			return
		}
		admitted, summaries := budget.admit(wr.PersonID, wr, now)
		if admitted {
			record(ctx, func(ctx context.Context) { cfg.Record(ctx, wr) })
		} else {
			cfg.Suppressed(ctx, RefusalSuppressedBudget)
		}
		if len(summaries) == 0 {
			return
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), AuditWriteTimeout)
		defer cancel()
		if err := cfg.RecordSummaries(sctx, summaryRows(summaries)); err != nil {
			if fresh := budget.carry(summaries); fresh > 0 {
				cfg.SummariesDeferred(ctx, fresh)
			}
		}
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
			wr, claims, ok := verifiedRefusal(cfg.Verifier, r)
			if !ok {
				cfg.Anonymous(r.Context(), aw.status)
				return
			}
			wr.Method, wr.Route, wr.Status, wr.Code = r.Method, route, aw.status, aw.code()
			wr.CommandID, wr.BeforeRouting = commandIDOf(r), true
			now := cfg.Now()
			wr.Duration = now.Sub(started)
			audit(r.Context(), wr, claims, now)
		})
	}
}

// refusalBudget counts each current person's refused-before-routing rows per window, and keeps the
// closed windows' summaries until a sweep writes them. Memory is bounded by the people refused in one
// window and the summaries still to write: closed windows are swept once a window.
type refusalBudget struct {
	mu        sync.Mutex
	limit     int
	window    time.Duration
	people    map[string]*personRefusals
	pending   map[summaryKey]pendingSummary // closed windows' summary rows not yet written
	lastSweep time.Time
}

// summaryKey names one summary row: one person's one window (review AUD N3-1).
type summaryKey struct {
	person string
	window int64 // the window's opening, Unix nanoseconds
}

// pendingSummary is a summary row still to write, and whether a failed sweep already counted it as
// deferred (each row is counted once, however often it is retried; review AUD N3-1).
type pendingSummary struct {
	row      WriteRecord
	deferred bool
}

// personRefusals is one person's window: when it opened, the rows it wrote, and the refusals it
// suppressed with the last of them and its time (the summary row's shape).
type personRefusals struct {
	opened     time.Time
	rows       int
	suppressed int
	last       WriteRecord
	lastAt     time.Time
}

// admit reports whether person may leave the row wr now and, when the sweep is due (once a window),
// hands back every summary row to write: every closed window's, and the ones a failed sweep carried.
func (b *refusalBudget) admit(person string, wr WriteRecord, now time.Time) (bool, []pendingSummary) {
	b.mu.Lock()
	defer b.mu.Unlock()
	closed := func(p *personRefusals) bool { return !now.Before(p.opened.Add(b.window)) }
	if p := b.people[person]; p != nil && closed(p) {
		b.close(person, p)
	}
	var due []pendingSummary
	if !now.Before(b.lastSweep.Add(b.window)) {
		for id, p := range b.people {
			if closed(p) {
				b.close(id, p)
			}
		}
		b.lastSweep = now
		for _, s := range b.pending {
			due = append(due, s)
		}
		clear(b.pending)
		slices.SortFunc(due, func(a, b pendingSummary) int {
			if c := strings.Compare(a.row.PersonID, b.row.PersonID); c != 0 {
				return c
			}
			return a.row.SummaryWindow.Compare(b.row.SummaryWindow)
		})
	}
	p := b.people[person]
	if p == nil {
		p = &personRefusals{opened: now}
		b.people[person] = p
	}
	if p.rows < b.limit {
		p.rows++
		return true, due
	}
	p.suppressed++
	p.last, p.lastAt = wr, now
	return false, due
}

// close ends person's window: its suppressed refusals become the window's summary row to write.
func (b *refusalBudget) close(person string, p *personRefusals) {
	delete(b.people, person)
	if p.suppressed == 0 {
		return
	}
	s := p.last
	// the stage's own row: the window's last refusal by what it was, who and when, never a request's
	// ids (review AUD N2-2, N3-3); named by person and window (N3-1)
	s.CommandID, s.Duration = "", 0
	s.Suppressed, s.SummaryWindow, s.OccurredAt = p.suppressed, p.opened, p.lastAt
	b.pending[summaryKey{person: person, window: p.opened.UnixNano()}] = pendingSummary{row: s}
}

// carry puts back the summary rows a sweep could not write, unchanged (a re-send is the same rows), and
// answers how many it had not counted as deferred before.
func (b *refusalBudget) carry(rows []pendingSummary) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	fresh := 0
	for _, s := range rows {
		if !s.deferred {
			fresh++
		}
		s.deferred = true
		b.pending[summaryKey{person: s.row.PersonID, window: s.row.SummaryWindow.UnixNano()}] = s
	}
	return fresh
}

// summaryRows are the rows of the pending summaries.
func summaryRows(due []pendingSummary) []WriteRecord {
	rows := make([]WriteRecord, len(due))
	for i, s := range due {
		rows[i] = s.row
	}
	return rows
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
