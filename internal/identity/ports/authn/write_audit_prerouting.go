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

// RefusalSummaryBatchMax is the most summary rows one sweep writes, oldest window first (review AUD
// M4-1); the rest stay pending for the next sweep.
const RefusalSummaryBatchMax = 500

// RefusalSummaryPendingMax is the most summary rows kept waiting for a sweep (review AUD M4-1). A row
// that finds them full is dropped and counted ([RefusalSuppressedDropped]); the rows already waiting
// stay.
const RefusalSummaryPendingMax = 10_000

// Why a verified caller's refused write left no row.
const (
	// RefusalSuppressedBudget: the person spent RefusalRowsPerMinute this window.
	RefusalSuppressedBudget = "budget"
	// RefusalSuppressedBusy: RefusalAuditConcurrency rows were already being written.
	RefusalSuppressedBusy = "busy"
	// RefusalSuppressedDropped: a window's summary row found RefusalSummaryPendingMax rows waiting and
	// was dropped. Counted once per summary row, not per refusal it summed.
	RefusalSuppressedDropped = "dropped"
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
// it was for, its status and code, the caller the token names, with stage "before_routing"). A refused
// request to an export route is recorded the same way (ADR 0092).
//
// The stage sits before every limiter, so it is bounded itself (review AUD N-1, N2-1..N2-3): at most
// [RefusalAuditConcurrency] refusals are judged and written at once, and one that finds no free slot is
// counted and dropped, never waits. In its slot the caller's freshness is judged first: a caller no
// longer current never reaches the budget. Each current person leaves at most [RefusalRowsPerMinute]
// rows a window, the rest counted as suppressed. A closed window's suppressed refusals become ONE
// summary row (the window's last refusal with the count, and no request's correlation: it is the
// stage's own row), written by the sweep that runs once a window, with every other closed window's
// summary (at most [RefusalSummaryBatchMax], oldest window first), in one statement under one
// [AuditWriteTimeout]. A sweep that fails, or does not run, leaves its rows for the next. At most
// [RefusalSummaryPendingMax] rows wait; one that finds them full is dropped and counted (review AUD M4-1).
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
		a := budget.admit(wr.PersonID, wr, now)
		if a.admitted {
			record(ctx, func(ctx context.Context) { cfg.Record(ctx, wr) })
		} else {
			cfg.Suppressed(ctx, RefusalSuppressedBudget)
		}
		countDropped(ctx, cfg.Suppressed, a.dropped)
		if len(a.due) == 0 {
			return
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), AuditWriteTimeout)
		defer cancel()
		if err := cfg.RecordSummaries(sctx, summaryRows(a.due)); err != nil {
			fresh, dropped := budget.carry(a.due)
			if fresh > 0 {
				cfg.SummariesDeferred(ctx, fresh)
			}
			countDropped(ctx, cfg.Suppressed, dropped)
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isReadMethod(r.Method) && !mayBeExport(r) {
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
			if route == "" || isReadMethod(r.Method) && !IsExportRoute(route) {
				return
			}
			wr, claims, ok := verifiedRefusal(cfg.Verifier, r)
			if !ok {
				cfg.Anonymous(r.Context(), aw.status)
				return
			}
			wr.Method, wr.Route, wr.Status, wr.Code = r.Method, route, aw.status, aw.code()
			wr.CommandID, wr.BeforeRouting = commandIDOf(r), true
			if IsExportRoute(route) {
				wr.IsExport, wr.Export = true, askedExport(r)
			}
			now := cfg.Now()
			wr.Duration = now.Sub(started)
			audit(r.Context(), wr, claims, now)
		})
	}
}

// refusalBudget counts each current person's refused-before-routing rows per window, and keeps the
// closed windows' summaries until a sweep writes them. Memory is bounded (review AUD M4-1): the people
// refused in one window, and at most [RefusalSummaryPendingMax] summaries still to write, of which a
// sweep (once a window) writes at most [RefusalSummaryBatchMax], oldest window first.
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

// admission is what [refusalBudget.admit] decides for one refusal: whether it leaves its row, the
// summary rows the sweep hands back to write (none unless the sweep is due), and how many summary
// rows found the pending summaries full and were dropped.
type admission struct {
	admitted bool
	due      []pendingSummary
	dropped  int
}

// admit decides whether person may leave the row wr now and, when the sweep is due (once a window),
// hands back the oldest [RefusalSummaryBatchMax] summary rows to write: the closed windows', and the
// ones a failed sweep carried.
func (b *refusalBudget) admit(person string, wr WriteRecord, now time.Time) admission {
	b.mu.Lock()
	defer b.mu.Unlock()
	var a admission
	closed := func(p *personRefusals) bool { return !now.Before(p.opened.Add(b.window)) }
	if p := b.people[person]; p != nil && closed(p) {
		a.dropped += b.close(person, p)
	}
	if !now.Before(b.lastSweep.Add(b.window)) {
		a.dropped += b.closeAll(closed)
		b.lastSweep = now
		a.due = b.oldest(RefusalSummaryBatchMax)
	}
	p := b.people[person]
	if p == nil {
		p = &personRefusals{opened: now}
		b.people[person] = p
	}
	if p.rows < b.limit {
		p.rows++
		a.admitted = true
		return a
	}
	p.suppressed++
	p.last, p.lastAt = wr, now
	return a
}

// closeAll ends every closed window, in order of opening and then person, so which summary a full
// pending set drops does not depend on map order; it answers how many it dropped.
func (b *refusalBudget) closeAll(closed func(*personRefusals) bool) int {
	var ended []string
	for id, p := range b.people {
		if closed(p) {
			ended = append(ended, id)
		}
	}
	slices.SortFunc(ended, func(x, y string) int {
		if c := b.people[x].opened.Compare(b.people[y].opened); c != 0 {
			return c
		}
		return strings.Compare(x, y)
	})
	dropped := 0
	for _, id := range ended {
		dropped += b.close(id, b.people[id])
	}
	return dropped
}

// oldest takes at most n pending summary rows out, oldest window first, then by person; the rest wait
// for the next sweep.
func (b *refusalBudget) oldest(n int) []pendingSummary {
	due := make([]pendingSummary, 0, len(b.pending))
	for _, s := range b.pending {
		due = append(due, s)
	}
	slices.SortFunc(due, func(x, y pendingSummary) int {
		if c := x.row.SummaryWindow.Compare(y.row.SummaryWindow); c != 0 {
			return c
		}
		return strings.Compare(x.row.PersonID, y.row.PersonID)
	})
	due = due[:min(n, len(due))]
	for _, s := range due {
		delete(b.pending, keyOf(s.row))
	}
	return due
}

// close ends person's window: its suppressed refusals become the window's summary row to write. It
// answers 1 when the row found the pending summaries full and was dropped.
func (b *refusalBudget) close(person string, p *personRefusals) int {
	delete(b.people, person)
	if p.suppressed == 0 {
		return 0
	}
	s := p.last
	// the stage's own row: the window's last refusal by what it was, who and when, never a request's
	// ids (review AUD N2-2, N3-3); named by person and window (N3-1)
	s.CommandID, s.Duration = "", 0
	s.Suppressed, s.SummaryWindow, s.OccurredAt = p.suppressed, p.opened, p.lastAt
	return b.keep(pendingSummary{row: s})
}

// keep adds a summary row to the pending ones unless they are full ([RefusalSummaryPendingMax]): a
// row that does not fit is dropped (1), the rows already waiting stay (review AUD M4-1).
func (b *refusalBudget) keep(s pendingSummary) int {
	k := keyOf(s.row)
	if _, waiting := b.pending[k]; !waiting && len(b.pending) >= RefusalSummaryPendingMax {
		return 1
	}
	b.pending[k] = s
	return 0
}

// keyOf names a summary row's pending entry.
func keyOf(row WriteRecord) summaryKey {
	return summaryKey{person: row.PersonID, window: row.SummaryWindow.UnixNano()}
}

// carry puts back the summary rows a sweep could not write, unchanged (a re-send is the same rows), and
// answers how many it had not counted as deferred before, and how many found the pending ones full and
// were dropped.
func (b *refusalBudget) carry(rows []pendingSummary) (fresh, dropped int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range rows {
		if !s.deferred {
			fresh++
		}
		s.deferred = true
		dropped += b.keep(s)
	}
	return fresh, dropped
}

// countDropped counts n summary rows the full pending set dropped ([RefusalSuppressedDropped]).
func countDropped(ctx context.Context, suppressed func(context.Context, string), n int) {
	for range n {
		suppressed(ctx, RefusalSuppressedDropped)
	}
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
