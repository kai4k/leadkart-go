package authn_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// refusalCounts records the pre-routing stage's counters.
type refusalCounts struct {
	mu         sync.Mutex
	statuses   []int
	suppressed map[string]int
}

func (a *refusalCounts) anonymous(_ context.Context, status int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.statuses = append(a.statuses, status)
}

func (a *refusalCounts) suppress(_ context.Context, reason string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.suppressed == nil {
		a.suppressed = map[string]int{}
	}
	a.suppressed[reason]++
}

func (a *refusalCounts) suppressedFor(reason string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.suppressed[reason]
}

// staleStamps reports every caller's stamp rotated (a revoked, suspended or signed-out person).
type staleStamps struct{}

func (staleStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return false, true, nil
}

// summaryLog is a summary table in small: rows named by person and window, a re-sent row a no-op (the
// writer's ON CONFLICT DO NOTHING). fail makes the next batches fail before writing; commitThenFail
// makes them write and then answer an error, as a deadline that cancels the client after COMMIT.
type summaryLog struct {
	mu             sync.Mutex
	batches        [][]authn.WriteRecord
	stored         map[string]authn.WriteRecord
	fail           int
	commitThenFail int
	deferred       int
}

func (s *summaryLog) record(_ context.Context, rows []authn.WriteRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail > 0 {
		s.fail--
		return errors.New("audit table unavailable")
	}
	if s.stored == nil {
		s.stored = map[string]authn.WriteRecord{}
	}
	for _, r := range rows {
		key := r.PersonID + "|" + r.SummaryWindow.String()
		if _, ok := s.stored[key]; !ok {
			s.stored[key] = r
		}
	}
	if s.commitThenFail > 0 {
		s.commitThenFail--
		return context.DeadlineExceeded
	}
	s.batches = append(s.batches, slices.Clone(rows))
	return nil
}

func (s *summaryLog) deferRows(_ context.Context, rows int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deferred += rows
}

// rows is every summary row of the batches that answered success, in order.
func (s *summaryLog) rows() []authn.WriteRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Concat(s.batches...)
}

// table is every summary row stored, once each.
func (s *summaryLog) table() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.stored)
}

// stalePeople reports the named people's stamps rotated (revoked, suspended, signed out), everyone
// else current.
type stalePeople map[string]bool

func (s stalePeople) IsFresh(_ context.Context, personID, _, _ string) (bool, bool, error) {
	return !s[personID], true, nil
}

// stepClock is a clock the test moves.
type stepClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *stepClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// preRouteWorld is the public chain in small: the pre-routing audit, a "limiter" that refuses before
// the mux when the test asks it to, and the edge write audit around the mux.
type preRouteWorld struct {
	claims *tokenclaims.Claims // nil: the token does not verify
	stamps authn.StampValidator
	record authn.WriteRecorder
	counts *refusalCounts
	clock  *stepClock
	// summaries records the sweeps (nil: discarded)
	summaries *summaryLog
	// people, when set, verifies each bearer as its own person (tokenPeople) instead of claims
	people bool
}

func (w preRouteWorld) handler() http.Handler {
	v := &fakeVerifier{claims: w.claims}
	if w.claims == nil {
		v = &fakeVerifier{err: http.ErrNoCookie}
	}
	var verifier authn.Verifier = v
	if w.people {
		verifier = tokenPeople{}
	}
	summaries := w.summaries
	if summaries == nil {
		summaries = &summaryLog{}
	}
	stamps := w.stamps
	if stamps == nil {
		stamps = alwaysFresh{}
	}
	clock := w.clock
	if clock == nil {
		clock = &stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	}
	mux := http.NewServeMux()
	mux.Handle("PATCH /api/v1/things/{thingId}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Conflict") != "" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	mux.Handle("POST /api/v1/purchase/bill-previews", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	limiter := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("X-Test-Refuse") {
			case "429":
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":"rate_limited"}`))
			case "422":
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"error":"idempotency.key_reuse"}`))
			default:
				next.ServeHTTP(w, r)
			}
		})
	}
	routeOf := func(r *http.Request) string {
		_, pattern := mux.Handler(r)
		return pattern
	}
	return authn.AuditRefusalsBeforeRouting(authn.RefusalAuditConfig{
		Verifier: verifier, Stamps: stamps, RouteOf: routeOf, Record: w.record, RecordSummaries: summaries.record,
		Anonymous: w.counts.anonymous, Suppressed: w.counts.suppress, SummariesDeferred: summaries.deferRows, Now: clock.now,
	})(limiter(authn.AuditWrites(w.record, clock.now)(mux)))
}

func refusedReq(t *testing.T, status string) *http.Request {
	t.Helper()
	r := auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing)
	r.Header.Set("X-Test-Refuse", status)
	return r
}

// Review AUD I-2: a verified, current caller's write refused before routing (a per-member 429, a
// misused idempotency key) is one write row naming the route it was for, the caller, the status and
// the code.
func TestAuditRefusalsBeforeRouting_RecordsAVerifiedCallersRefusal(t *testing.T) {
	t.Parallel()
	for status, code := range map[string]string{"429": "rate_limited", "422": "idempotency.key_reuse"} {
		var rows writeLog
		counts := &refusalCounts{}
		r := refusedReq(t, status)
		r.Header.Set("X-Command-Id", auditCommand)
		serveAudit(t, preRouteWorld{claims: withFreshness(memberClaims()), record: rows.record, counts: counts}.handler(), r)
		got := onlyRow(t, &rows)
		if !got.BeforeRouting || got.Route != "PATCH /api/v1/things/{thingId}" || got.Code != code || got.PersonID != memberClaims().Subject ||
			got.TenantID != tenantA || got.MembershipID != auditMember || got.CommandID != auditCommand || len(got.PathIDs) != 0 || got.Suppressed != 0 {
			t.Errorf("%s refusal = %+v, want one before-routing row by the member", status, got)
		}
		if len(counts.statuses) != 0 {
			t.Errorf("%s: a verified refusal was counted as anonymous", status)
		}
	}
}

// The deliberate exception (ADR 0087 decision 5): an anonymous refusal before routing (the per-address
// 429 a flood draws) leaves no row and is counted instead; a write that reached the mux is the edge
// audit's one row; a request for no route of the API is nothing.
func TestAuditRefusalsBeforeRouting_CountsAnonymousRefusalsAndNeverDoubles(t *testing.T) {
	t.Parallel()
	var rows writeLog
	counts := &refusalCounts{}
	serveAudit(t, preRouteWorld{record: rows.record, counts: counts}.handler(), refusedReq(t, "429"))
	if len(rows.rows) != 0 || len(counts.statuses) != 1 || counts.statuses[0] != http.StatusTooManyRequests {
		t.Fatalf("anonymous 429: rows %+v counted %v, want no row and one count", rows.rows, counts.statuses)
	}

	h := preRouteWorld{claims: withFreshness(memberClaims()), record: rows.record, counts: counts}.handler()
	serveAudit(t, h, auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing))
	if got := onlyRow(t, &rows); got.BeforeRouting || got.Status != http.StatusOK {
		t.Fatalf("a routed write = %+v, want the edge row only", got)
	}
	rows = writeLog{}
	refused := auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing)
	refused.Header.Set("X-Test-Conflict", "1")
	serveAudit(t, h, refused)
	if got := onlyRow(t, &rows); got.BeforeRouting || got.Status != http.StatusConflict {
		t.Fatalf("a write the route refused = %+v, want the edge row only", got)
	}
	rows = writeLog{}
	nowhere := auditReq(t, http.MethodPost, "/api/v1/nowhere")
	nowhere.Header.Set("X-Test-Refuse", "429")
	serveAudit(t, h, nowhere)
	if len(rows.rows) != 0 {
		t.Fatalf("a refusal for no route = %+v, want nothing", rows.rows)
	}
}

// Review AUD N-1: a revoked, suspended or signed-out person's token still verifies, but its caller is
// not current: the refusal is anonymous (counted, no row), judged by the auth gate's own stamp check.
func TestAuditRefusalsBeforeRouting_AStaleCallerIsAnonymous(t *testing.T) {
	t.Parallel()
	var rows writeLog
	counts := &refusalCounts{}
	serveAudit(t, preRouteWorld{claims: withFreshness(memberClaims()), stamps: staleStamps{}, record: rows.record, counts: counts}.handler(),
		refusedReq(t, "429"))
	if len(rows.rows) != 0 || len(counts.statuses) != 1 {
		t.Fatalf("a revoked caller's refusal: rows %+v counted %v, want no row and one anonymous count", rows.rows, counts.statuses)
	}
}

// Review AUD N-1, N2-2: one person's flood of refused writes leaves at most RefusalRowsPerMinute rows a
// window; the rest are counted as suppressed, and ONE summary row (the last refusal by what and who,
// with the count, and no request's command id or duration) is written by the sweep once the window has
// closed.
func TestAuditRefusalsBeforeRouting_AFloodSpendsABudgetAndLeavesOneSummary(t *testing.T) {
	t.Parallel()
	var rows writeLog
	counts := &refusalCounts{}
	summaries := &summaryLog{}
	clock := &stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	h := preRouteWorld{claims: withFreshness(memberClaims()), record: rows.record, counts: counts, clock: clock, summaries: summaries}.handler()
	const flood = 50
	for range flood {
		r := refusedReq(t, "429")
		r.Header.Set("X-Command-Id", auditCommand)
		serveAudit(t, h, r)
		clock.advance(time.Second)
	}
	if len(rows.rows) != authn.RefusalRowsPerMinute || counts.suppressedFor(authn.RefusalSuppressedBudget) != flood-authn.RefusalRowsPerMinute {
		t.Fatalf("a flood of %d left %d rows and suppressed %d, want %d rows and %d suppressed",
			flood, len(rows.rows), counts.suppressedFor(authn.RefusalSuppressedBudget), authn.RefusalRowsPerMinute, flood-authn.RefusalRowsPerMinute)
	}
	if len(summaries.rows()) != 0 {
		t.Fatalf("a summary before its window closed: %+v", summaries.rows())
	}

	clock.advance(time.Minute)
	serveAudit(t, h, refusedReq(t, "422"))
	if len(rows.rows) != authn.RefusalRowsPerMinute+1 || rows.rows[authn.RefusalRowsPerMinute].Status != http.StatusUnprocessableEntity {
		t.Fatalf("after the window: %d rows, want the budget and the new 422: %+v", len(rows.rows), rows.rows)
	}
	got := summaries.rows()
	if len(got) != 1 || got[0].Suppressed != flood-authn.RefusalRowsPerMinute || got[0].Status != http.StatusTooManyRequests ||
		!got[0].BeforeRouting || got[0].PersonID != memberClaims().Subject || got[0].CommandID != "" || got[0].Duration != 0 ||
		!got[0].SummaryWindow.Equal(time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)) ||
		!got[0].OccurredAt.Equal(time.Date(2026, 12, 13, 10, 0, flood-1, 0, time.UTC)) {
		t.Errorf("summary rows = %+v, want the window's last 429 (at its own time, review AUD N3-3) with %d suppressed and no request's ids", got, flood-authn.RefusalRowsPerMinute)
	}
}

// Review AUD N2-1: a caller no longer current never touches the budget: a revoked token's 15 refusals
// are 15 anonymous counts, nothing suppressed, and no summary row ever names its person, while a
// current person's budget is untouched by them.
func TestAuditRefusalsBeforeRouting_AStaleCallerNeverSpendsTheBudget(t *testing.T) {
	t.Parallel()
	var rows writeLog
	counts := &refusalCounts{}
	summaries := &summaryLog{}
	clock := &stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	const revoked = "0190a000-0000-7000-8000-000000000001"
	h := preRouteWorld{people: true, stamps: stalePeople{revoked: true}, record: rows.record, counts: counts, clock: clock, summaries: summaries}.handler()
	send := func(token string) {
		r := refusedReq(t, "429")
		r.Header.Set("Authorization", "Bearer "+token)
		serveAudit(t, h, r)
	}
	for range 15 {
		send("000000000001")
	}
	clock.advance(2 * time.Minute)
	send("000000000001")
	send("000000000002") // a current person's refusal runs the sweep
	if len(rows.rows) != 1 || rows.rows[0].PersonID != "0190a000-0000-7000-8000-000000000002" {
		t.Fatalf("rows = %+v, want only the current person's", rows.rows)
	}
	if len(summaries.rows()) != 0 || counts.suppressedFor(authn.RefusalSuppressedBudget) != 0 || len(counts.statuses) != 16 {
		t.Fatalf("summaries %+v, suppressed %d, anonymous %d: want no summary, nothing suppressed, 16 anonymous",
			summaries.rows(), counts.suppressedFor(authn.RefusalSuppressedBudget), len(counts.statuses))
	}
}

// Review AUD N2-3: a sweep writes every closed window's summary in ONE batch, on one request: N people
// over budget in a window are one call with N rows.
func TestAuditRefusalsBeforeRouting_OneSweepIsOneBatch(t *testing.T) {
	t.Parallel()
	var rows writeLog
	summaries := &summaryLog{}
	clock := &stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	h := preRouteWorld{people: true, record: rows.record, counts: &refusalCounts{}, clock: clock, summaries: summaries}.handler()
	const people = 7
	for p := range people {
		for range authn.RefusalRowsPerMinute + 2 {
			r := refusedReq(t, "429")
			r.Header.Set("Authorization", "Bearer "+strconv.Itoa(100000000000+p))
			serveAudit(t, h, r)
		}
	}
	clock.advance(time.Minute)
	r := refusedReq(t, "429")
	r.Header.Set("Authorization", "Bearer 999999999999")
	serveAudit(t, h, r)
	if len(summaries.batches) != 1 || len(summaries.batches[0]) != people {
		t.Fatalf("summary batches = %d (%v), want one batch of %d rows", len(summaries.batches), summaries.batches, people)
	}
	for _, s := range summaries.batches[0] {
		if s.Suppressed != 2 {
			t.Errorf("summary %+v, want 2 suppressed", s)
		}
	}
}

// Review AUD N2-2, N2-3, N3-1: a failed sweep loses no summary, only delays it, and never doubles it.
// A sweep whose batch fails sends the same rows again at the next sweep, each window its own row,
// counted as deferred once however often it fails.
func TestAuditRefusalsBeforeRouting_AFailedSweepSendsTheSameRowsAgain(t *testing.T) {
	t.Parallel()
	var rows writeLog
	summaries := &summaryLog{fail: 2}
	clock := &stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	h := preRouteWorld{claims: withFreshness(memberClaims()), record: rows.record, counts: &refusalCounts{}, clock: clock, summaries: summaries}.handler()
	window := func(refusals int) {
		for range refusals {
			serveAudit(t, h, refusedReq(t, "429"))
		}
		clock.advance(time.Minute)
	}
	window(authn.RefusalRowsPerMinute + 3)
	window(authn.RefusalRowsPerMinute + 4) // its first refusal runs the first failing sweep
	window(1)                              // the second failing sweep: both windows' rows
	if len(summaries.rows()) != 0 || summaries.deferred != 2 {
		t.Fatalf("after two failed sweeps: summaries %+v deferred %d, want none written and each window's row deferred once",
			summaries.rows(), summaries.deferred)
	}
	window(1)
	got := summaries.rows()
	if len(got) != 2 || got[0].Suppressed != 3 || got[1].Suppressed != 4 || !got[0].SummaryWindow.Before(got[1].SummaryWindow) {
		t.Fatalf("summaries = %+v, want each window's own row: 3, then 4", got)
	}
}

// Review AUD N3-1: a batch that commits but answers an error (the deadline cancels the client after
// COMMIT) is sent again unchanged; the re-send writes nothing twice, and the row is counted as deferred
// once.
func TestAuditRefusalsBeforeRouting_AnAmbiguousSweepWritesEachRowOnce(t *testing.T) {
	t.Parallel()
	var rows writeLog
	summaries := &summaryLog{commitThenFail: 1}
	clock := &stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	h := preRouteWorld{claims: withFreshness(memberClaims()), record: rows.record, counts: &refusalCounts{}, clock: clock, summaries: summaries}.handler()
	for range authn.RefusalRowsPerMinute + 3 {
		serveAudit(t, h, refusedReq(t, "429"))
	}
	clock.advance(time.Minute)
	serveAudit(t, h, refusedReq(t, "429")) // the sweep commits, then answers an error
	clock.advance(time.Minute)
	serveAudit(t, h, refusedReq(t, "429")) // the re-send
	if got := summaries.rows(); len(got) != 1 || got[0].Suppressed != 3 {
		t.Fatalf("re-sent batch = %+v, want the same one row", got)
	}
	if summaries.table() != 1 || summaries.deferred != 1 {
		t.Fatalf("stored %d summary rows, deferred %d; want exactly one row, deferred once", summaries.table(), summaries.deferred)
	}
}

// blockingRows is a recorder that holds every write until released, and remembers how many it held
// at once.
type blockingRows struct {
	mu      sync.Mutex
	in, max int
	release chan struct{}
	entered chan struct{}
}

func (b *blockingRows) record(context.Context, authn.WriteRecord) {
	b.mu.Lock()
	b.in++
	b.max = max(b.max, b.in)
	b.mu.Unlock()
	b.entered <- struct{}{}
	<-b.release
	b.mu.Lock()
	b.in--
	b.mu.Unlock()
}

// tokenPeople verifies each bearer as a member of its own: one caller per token.
type tokenPeople struct{}

func (tokenPeople) Verify(token string) (*tokenclaims.Claims, error) {
	c := withFreshness(memberClaims())
	c.Subject = "0190a000-0000-7000-8000-" + token
	return c, nil
}

// Review AUD N-1: at most RefusalAuditConcurrency refused-before-routing rows are written at once; a
// refusal that finds no free slot is counted and dropped at once, never waits for one.
func TestAuditRefusalsBeforeRouting_NeverHoldsMoreThanItsSlots(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const callers = 3 * authn.RefusalAuditConcurrency
		rows := &blockingRows{release: make(chan struct{}), entered: make(chan struct{}, callers)}
		busy := make(chan string, callers)
		counts := &refusalCounts{}
		mux := http.NewServeMux()
		mux.Handle("PATCH /api/v1/things/{thingId}", http.NotFoundHandler())
		h := authn.AuditRefusalsBeforeRouting(authn.RefusalAuditConfig{
			Verifier: tokenPeople{}, Stamps: alwaysFresh{}, Record: rows.record, Anonymous: counts.anonymous,
			RecordSummaries: (&summaryLog{}).record, SummariesDeferred: func(context.Context, int) {},
			Suppressed: func(_ context.Context, reason string) { busy <- reason },
			RouteOf:    func(r *http.Request) string { _, p := mux.Handler(r); return p },
			Now:        (&stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}).now,
		})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }))

		var done sync.WaitGroup
		for i := range callers {
			done.Add(1)
			go func() {
				defer done.Done()
				r := auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing)
				r.Header.Set("Authorization", "Bearer "+strconv.Itoa(100000000000+i))
				serveAudit(t, h, r)
			}()
		}
		for range authn.RefusalAuditConcurrency {
			<-rows.entered
		}
		// every refusal but the ones holding a slot is counted and answered while the slots are held
		for i := range callers - authn.RefusalAuditConcurrency {
			select {
			case reason := <-busy:
				if reason != authn.RefusalSuppressedBusy {
					t.Fatalf("a refusal was suppressed for %q, want %q", reason, authn.RefusalSuppressedBusy)
				}
			case <-time.After(5 * time.Second):
				close(rows.release)
				t.Fatalf("only %d of %d refusals were dropped while the slots were held: more than %d rows are written at once",
					i, callers-authn.RefusalAuditConcurrency, authn.RefusalAuditConcurrency)
			}
		}
		close(rows.release)
		done.Wait()
		if rows.max != authn.RefusalAuditConcurrency {
			t.Fatalf("%d rows were written at once, want at most (and here exactly) %d", rows.max, authn.RefusalAuditConcurrency)
		}
	})
}

// slowStamps holds the stamp check of every person but fresh until released (each held check holds a
// slot), then answers stale: those refusals never reach the budget.
type slowStamps struct {
	fresh   string
	entered chan struct{}
	release chan struct{}
}

func (s slowStamps) IsFresh(_ context.Context, personID, _, _ string) (bool, bool, error) {
	if personID == s.fresh {
		return true, true, nil
	}
	s.entered <- struct{}{}
	<-s.release
	return false, true, nil
}

// Review AUD N2-2: a summary whose sweep is due while no slot is free is not dropped: the refusal that
// finds no slot is counted busy and runs no sweep, and the next refusal that finds a slot writes the
// summary with its whole count.
func TestAuditRefusalsBeforeRouting_ASummaryWaitsForAFreeSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const member = "0190a000-0000-7000-8000-000000000001"
		clock := &stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
		summaries := &summaryLog{}
		counts := &refusalCounts{}
		var rows writeLog
		stamps := slowStamps{fresh: member, entered: make(chan struct{}, authn.RefusalAuditConcurrency), release: make(chan struct{})}
		h := preRouteWorld{people: true, stamps: stamps, record: rows.record, counts: counts, clock: clock, summaries: summaries}.handler()
		send := func(token string) {
			r := refusedReq(t, "429")
			r.Header.Set("Authorization", "Bearer "+token)
			serveAudit(t, h, r)
		}
		for range authn.RefusalRowsPerMinute + 5 {
			send("000000000001")
		}
		clock.advance(time.Minute)

		var done sync.WaitGroup
		for i := range authn.RefusalAuditConcurrency {
			done.Go(func() { send(strconv.Itoa(200000000000 + i)) })
			<-stamps.entered
		}
		send("000000000001") // the sweep is due, but no slot is free
		if counts.suppressedFor(authn.RefusalSuppressedBusy) != 1 || len(summaries.rows()) != 0 {
			t.Fatalf("busy %d, summaries %+v: want the refusal counted busy and no sweep yet",
				counts.suppressedFor(authn.RefusalSuppressedBusy), summaries.rows())
		}
		close(stamps.release)
		done.Wait()
		send("000000000001")
		if got := summaries.rows(); len(got) != 1 || got[0].Suppressed != 5 || got[0].PersonID != member {
			t.Fatalf("summaries = %+v, want the member's one summary of 5", got)
		}
	})
}

// floodPeople has each of n people (bearer token base+i) spend their budget and be suppressed once in
// the current window, writing nothing else.
func floodPeople(t *testing.T, h http.Handler, base, n int) {
	t.Helper()
	for p := range n {
		for range authn.RefusalRowsPerMinute + 1 {
			r := refusedReq(t, "429")
			r.Header.Set("Authorization", "Bearer "+strconv.Itoa(base+p))
			serveAudit(t, h, r)
		}
	}
}

// sweepAgain moves to the next window and refuses one write of a person not in the flood, which runs
// the sweep.
func sweepAgain(t *testing.T, h http.Handler, clock *stepClock) {
	t.Helper()
	clock.advance(time.Minute)
	r := refusedReq(t, "429")
	r.Header.Set("Authorization", "Bearer 999999999999")
	serveAudit(t, h, r)
}

// Review AUD M4-1: a sweep writes at most RefusalSummaryBatchMax summary rows, oldest window first;
// the rest wait for the next sweep.
func TestAuditRefusalsBeforeRouting_ASweepWritesAtMostItsBatch(t *testing.T) {
	t.Parallel()
	summaries := &summaryLog{}
	clock := &stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	h := preRouteWorld{people: true, record: func(context.Context, authn.WriteRecord) {}, counts: &refusalCounts{}, clock: clock, summaries: summaries}.handler()
	floodPeople(t, h, 100000000000, authn.RefusalSummaryBatchMax+1)
	sweepAgain(t, h, clock)
	sweepAgain(t, h, clock)
	if len(summaries.batches) != 2 || len(summaries.batches[0]) != authn.RefusalSummaryBatchMax || len(summaries.batches[1]) != 1 {
		t.Fatalf("summary batches of %v rows, want %d then 1", batchSizes(summaries), authn.RefusalSummaryBatchMax)
	}
	if last := summaries.batches[1][0].PersonID; last != "0190a000-0000-7000-8000-"+strconv.Itoa(100000000000+authn.RefusalSummaryBatchMax) {
		t.Fatalf("the row left for the second sweep is %s's, want the last person's in order", last)
	}
}

// Review AUD M4-1: at most RefusalSummaryPendingMax summary rows wait for a sweep; a row that finds
// them full is dropped and counted (reason dropped), and the ones waiting are all written.
func TestAuditRefusalsBeforeRouting_PendingSummariesAreBounded(t *testing.T) {
	t.Parallel()
	summaries := &summaryLog{}
	counts := &refusalCounts{}
	clock := &stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	h := preRouteWorld{people: true, record: func(context.Context, authn.WriteRecord) {}, counts: counts, clock: clock, summaries: summaries}.handler()
	floodPeople(t, h, 100000000000, authn.RefusalSummaryPendingMax+1)
	for range authn.RefusalSummaryPendingMax/authn.RefusalSummaryBatchMax + 1 {
		sweepAgain(t, h, clock)
	}
	if got, dropped := len(summaries.rows()), counts.suppressedFor(authn.RefusalSuppressedDropped); got != authn.RefusalSummaryPendingMax || dropped != 1 {
		t.Fatalf("%d summary rows written, %d dropped; want %d written and the one past the cap dropped and counted",
			got, dropped, authn.RefusalSummaryPendingMax)
	}
	if summaries.table() != authn.RefusalSummaryPendingMax {
		t.Fatalf("%d summary rows stored, want %d", summaries.table(), authn.RefusalSummaryPendingMax)
	}
	last := "0190a000-0000-7000-8000-" + strconv.Itoa(100000000000+authn.RefusalSummaryPendingMax)
	for _, r := range summaries.rows() {
		if r.PersonID == last {
			t.Fatalf("the last person's row was written; want the row that arrived at a full set dropped, in order")
		}
	}
}

func batchSizes(s *summaryLog) []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	sizes := make([]int, len(s.batches))
	for i, b := range s.batches {
		sizes[i] = len(b)
	}
	return sizes
}

// Review AUD M4-1: a sweep that cannot write every pending summary writes the oldest windows first,
// whoever they belong to: a row a failed sweep carried goes before a later window's.
func TestAuditRefusalsBeforeRouting_ASweepWritesTheOldestWindowsFirst(t *testing.T) {
	t.Parallel()
	summaries := &summaryLog{fail: 1}
	clock := &stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	h := preRouteWorld{people: true, record: func(context.Context, authn.WriteRecord) {}, counts: &refusalCounts{}, clock: clock, summaries: summaries}.handler()
	const base = 100000000000
	floodPeople(t, h, base+authn.RefusalSummaryBatchMax+1, 1) // window 1: the person last in id order
	clock.advance(time.Minute)
	floodPeople(t, h, base, authn.RefusalSummaryBatchMax) // window 2; its first refusal's sweep fails
	sweepAgain(t, h, clock)
	first := summaries.rows()
	if len(first) != authn.RefusalSummaryBatchMax || first[0].PersonID != "0190a000-0000-7000-8000-"+strconv.Itoa(base+authn.RefusalSummaryBatchMax+1) {
		t.Fatalf("first written batch of %d rows starts with %s; want %d rows, the first window's row first",
			len(first), first[0].PersonID, authn.RefusalSummaryBatchMax)
	}
}
