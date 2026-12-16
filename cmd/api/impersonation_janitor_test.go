package main

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// endLog records the end events the janitor writes, as "session reason".
type endLog struct {
	mu   sync.Mutex
	ends []string
}

func (l *endLog) Record(_ context.Context, sess impersonation.Session, why impersonation.EndReason) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ends = append(l.ends, sess.ID()+" "+string(why))
	return nil
}

func (l *endLog) got() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.ends...)
}

func janitorSession(t *testing.T, store impersonation.Store, d time.Duration, now time.Time) impersonation.Session {
	t.Helper()
	sess, err := impersonation.NewSession("0190a000-0000-7000-8000-0000000000e7", "0190a000-0000-7000-8000-0000000000e8",
		"janitor test ticket 9100", d, now)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatal(err)
	}
	return sess
}

// Review AUD N2-4: a janitor tick takes each expired session out and writes its end, reason expired,
// exactly once; a live session is left alone.
func TestImpersonationJanitor_ATickEndsEachExpiredSessionOnce(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	clock := at
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return clock })
	expired := []impersonation.Session{janitorSession(t, store, time.Minute, at), janitorSession(t, store, time.Minute, at)}
	live := janitorSession(t, store, time.Hour, at)
	clock = at.Add(2 * time.Minute)
	ends := &endLog{}
	j := newImpersonationJanitor(store, ends, silentLogger(), metric.NewMeterProvider().Meter("test"))

	j.tick(t.Context())
	j.tick(t.Context())
	got := ends.got()
	if len(got) != 2 || !strings.Contains(strings.Join(got, ","), expired[0].ID()+" expired") ||
		!strings.Contains(strings.Join(got, ","), expired[1].ID()+" expired") {
		t.Fatalf("ends = %v, want each expired session once, reason expired", got)
	}
	if _, err := store.GetByID(t.Context(), live.ID()); err != nil {
		t.Fatalf("the live session was touched: %v", err)
	}
}

// Review AUD N2-4: the gate takes a dead operator's session out and queues its end; the janitor, not
// the request, writes it with its reason.
func TestImpersonationJanitor_WritesTheEndsTheGateQueued(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return at })
	sess := janitorSession(t, store, time.Hour, at)
	ends := &endLog{}
	j := newImpersonationJanitor(store, ends, silentLogger(), metric.NewMeterProvider().Meter("test"))
	// what the gate does (SecurityStampValidator.EndSession, wired with j.enqueue): take, then queue
	taken, err := store.Remove(t.Context(), sess.ID(), impersonation.EndStampRotated)
	if err != nil {
		t.Fatal(err)
	}
	j.enqueue(t.Context(), taken, impersonation.EndStampRotated)
	if got := ends.got(); len(got) != 0 {
		t.Fatalf("queueing wrote %v, want nothing until the janitor runs", got)
	}
	j.tick(t.Context())
	if got := ends.got(); len(got) != 1 || got[0] != sess.ID()+" stamp_rotated" {
		t.Fatalf("ends = %v, want the queued stamp_rotated end", got)
	}
}

// Review AUD N2-4: the queue is bounded: an end that does not fit is counted and logged at WARN, and
// the gate never waits.
func TestImpersonationJanitor_AFullQueueCountsTheEndAndNeverWaits(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return at })
	reader := metric.NewManualReader()
	mp := metric.NewMeterProvider(metric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) }) // arch-test:context-background — cleanup runs after the test context is canceled
	logs := &bytes.Buffer{}
	j := newImpersonationJanitor(store, &endLog{}, slog.New(slog.NewTextHandler(logs, nil)), mp.Meter("test"))
	sess := janitorSession(t, store, time.Hour, at)
	for range implicitEndQueueCapacity + 1 {
		j.enqueue(t.Context(), sess, impersonation.EndSignedInElsewhere)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	var dropped int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "leadkart.api.impersonation_end_dropped" {
				for _, dp := range sum.DataPoints {
					dropped += dp.Value
				}
			}
		}
	}
	if dropped != 1 || !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("dropped %d, logs %q; want the one end past the capacity counted and logged at WARN", dropped, logs.String())
	}
}

// Review AUD N2-4: serve writes a queued end at once and the expired sessions every interval, and
// returns when its context ends (the bubble fails on a goroutine left behind).
func TestImpersonationJanitor_RunStopsWithTheServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := identitytest.NewImpersonationMemoryStore(time.Now)
		ends := &endLog{}
		j := newImpersonationJanitor(store, ends, silentLogger(), metric.NewMeterProvider().Meter("test"))
		expiring := janitorSession(t, store, time.Minute, time.Now()) // arch-test:wall-clock — the synctest bubble's fake clock
		queued := janitorSession(t, store, time.Hour, time.Now())     // arch-test:wall-clock — the synctest bubble's fake clock
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			j.serve(ctx)
			close(stopped)
		}()
		if _, err := store.Remove(t.Context(), queued.ID(), impersonation.EndStampRotated); err != nil {
			t.Fatal(err)
		}
		j.enqueue(t.Context(), queued, impersonation.EndSignedInElsewhere)
		synctest.Wait()
		if got := ends.got(); len(got) != 1 || got[0] != queued.ID()+" signed_in_elsewhere" {
			t.Fatalf("ends = %v, want the queued end written at once", got)
		}
		time.Sleep(time.Minute + impersonationJanitorInterval) // arch-test:wait-justified — fake time inside the synctest bubble: passes one interval at once
		synctest.Wait()
		if got := ends.got(); len(got) != 2 || got[1] != expiring.ID()+" expired" {
			t.Fatalf("ends = %v, want the expired session's end after an interval", got)
		}
		cancel()
		select {
		case <-stopped:
		case <-time.After(time.Minute):
			t.Fatal("serve did not return when its context ended")
		}
	})
}

// mainRunsTheJanitor reports whether src (main.go) calls <x>.Janitor.serve(...) inside run.
func mainRunsTheJanitor(t *testing.T, src string) bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "run" || fd.Body == nil {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if run, ok := call.Fun.(*ast.SelectorExpr); ok && run.Sel.Name == "serve" {
				if janitor, ok := run.X.(*ast.SelectorExpr); ok && janitor.Sel.Name == "Janitor" {
					found = true
				}
			}
			return true
		})
	}
	return found
}

// Review AUD N2-4: main runs the impersonation janitor with the server, or no implicit end is ever
// written.
func TestImpersonationJanitor_MainRunsIt(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !mainRunsTheJanitor(t, string(src)) {
		t.Fatal("run does not run wiring.Janitor: no expired or gate-ended session would leave its end event")
	}
	// the negative fixture: the same scan over a run that forgot it
	if mainRunsTheJanitor(t, "package main\nfunc run() { g.Go(func() error { return srv.ListenAndServe() }) }\n") {
		t.Fatal("the scan found the janitor where there is none")
	}
}

// stalledEnds is an audit table that is down: each end event takes two seconds whatever its context,
// and the first one stops the server (cancels the janitor's context).
type stalledEnds struct {
	endLog
	stop context.CancelFunc
}

func (s *stalledEnds) Record(ctx context.Context, sess impersonation.Session, why impersonation.EndReason) error {
	s.stop()
	time.Sleep(2 * time.Second) // arch-test:wait-justified — fake time inside the synctest bubble: a write stalled on a down database
	return s.endLog.Record(ctx, sess, why)
}

// Review AUD N3-2: a tick stops between ends once its context is done, so shutdown is not held past its
// timeout by one stalled write after another: the queued ends and the expired sessions alike.
func TestImpersonationJanitor_ATickStopsWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	for name, queued := range map[string]bool{"queued ends": true, "expired sessions": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now() // arch-test:wall-clock — the synctest bubble's fake clock
				store := identitytest.NewImpersonationMemoryStore(time.Now)
				ctx, cancel := context.WithCancel(t.Context())
				ends := &stalledEnds{stop: cancel}
				j := newImpersonationJanitor(store, ends, silentLogger(), metric.NewMeterProvider().Meter("test"))
				for range 3 {
					sess := janitorSession(t, store, time.Minute, start)
					if queued {
						if _, err := store.Remove(t.Context(), sess.ID(), impersonation.EndStampRotated); err != nil {
							t.Fatal(err)
						}
						j.enqueue(t.Context(), sess, impersonation.EndStampRotated)
					}
				}
				time.Sleep(2 * time.Minute) // arch-test:wait-justified — fake time inside the synctest bubble: the sessions expire
				began := time.Now()         // arch-test:wall-clock — the synctest bubble's fake clock
				j.tick(ctx)
				if took, got := time.Since(began), ends.got(); len(got) != 1 || took > 2*time.Second {
					t.Fatalf("tick wrote %d ends in %v after its context ended; want it to stop after the one in flight", len(got), took)
				}
			})
		})
	}
}
