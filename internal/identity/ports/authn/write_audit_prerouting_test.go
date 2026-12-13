package authn_test

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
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
	claims *jwt.Claims // nil: the token does not verify
	stamps authn.StampValidator
	record authn.WriteRecorder
	counts *refusalCounts
	clock  *stepClock
}

func (w preRouteWorld) handler() http.Handler {
	v := &fakeVerifier{claims: w.claims}
	if w.claims == nil {
		v = &fakeVerifier{err: http.ErrNoCookie}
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
		Verifier: v, Stamps: stamps, RouteOf: routeOf, Record: w.record, Anonymous: w.counts.anonymous,
		Suppressed: w.counts.suppress, Now: clock.now,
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

// Review AUD N-1: one person's flood of refused writes leaves at most RefusalRowsPerMinute rows a
// window; the rest are counted as suppressed, and ONE summary row (the last refusal, with the count)
// lands once the window has closed, before the next window's first row.
func TestAuditRefusalsBeforeRouting_AFloodSpendsABudgetAndLeavesOneSummary(t *testing.T) {
	t.Parallel()
	var rows writeLog
	counts := &refusalCounts{}
	clock := &stepClock{at: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	h := preRouteWorld{claims: withFreshness(memberClaims()), record: rows.record, counts: counts, clock: clock}.handler()
	const flood = 50
	for range flood {
		serveAudit(t, h, refusedReq(t, "429"))
		clock.advance(time.Second)
	}
	if len(rows.rows) != authn.RefusalRowsPerMinute || counts.suppressedFor(authn.RefusalSuppressedBudget) != flood-authn.RefusalRowsPerMinute {
		t.Fatalf("a flood of %d left %d rows and suppressed %d, want %d rows and %d suppressed",
			flood, len(rows.rows), counts.suppressedFor(authn.RefusalSuppressedBudget), authn.RefusalRowsPerMinute, flood-authn.RefusalRowsPerMinute)
	}

	clock.advance(time.Minute)
	serveAudit(t, h, refusedReq(t, "422"))
	if len(rows.rows) != authn.RefusalRowsPerMinute+2 {
		t.Fatalf("after the window: %d rows, want the budget, one summary and the new row: %+v", len(rows.rows), rows.rows)
	}
	summary, next := rows.rows[authn.RefusalRowsPerMinute], rows.rows[authn.RefusalRowsPerMinute+1]
	if summary.Suppressed != flood-authn.RefusalRowsPerMinute || summary.Status != http.StatusTooManyRequests || !summary.BeforeRouting ||
		summary.PersonID != memberClaims().Subject {
		t.Errorf("summary row = %+v, want the window's last 429 with %d suppressed", summary, flood-authn.RefusalRowsPerMinute)
	}
	if next.Suppressed != 0 || next.Status != http.StatusUnprocessableEntity {
		t.Errorf("next window's row = %+v, want the 422 itself", next)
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

func (tokenPeople) Verify(token string) (*jwt.Claims, error) {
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
