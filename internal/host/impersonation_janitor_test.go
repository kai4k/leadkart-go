package host_test

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// endLog is an ender over a store: it takes the session out and records "session reason" for each
// session it ended.
type endLog struct {
	store impersonation.Store
	mu    sync.Mutex
	ends  []string
}

func (l *endLog) End(ctx context.Context, id string, why impersonation.EndReason) (bool, error) {
	if _, err := l.store.Remove(ctx, impersonation.ID(id), why); err != nil {
		return false, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ends = append(l.ends, id+" "+string(why))
	return true, nil
}

func (l *endLog) got() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.ends...)
}

func janitorSession(t *testing.T, store impersonation.Store, d time.Duration, now time.Time) impersonation.Session {
	t.Helper()
	sess, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "0190a000-0000-7000-8000-0000000000e7", "0190a000-0000-7000-8000-0000000000e8",
		"janitor test ticket 9100", d, now)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatal(err)
	}
	return sess
}

// Review AUD N2-4: a janitor tick ends each expired session, reason expired, exactly once; a live
// session is left alone.
func TestImpersonationJanitor_ATickEndsEachExpiredSessionOnce(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	clock := at
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return clock })
	expired := []impersonation.Session{janitorSession(t, store, time.Minute, at), janitorSession(t, store, time.Minute, at)}
	live := janitorSession(t, store, time.Hour, at)
	clock = at.Add(2 * time.Minute)
	ends := &endLog{store: store}
	j := host.NewImpersonationJanitor(store, ends, hosttest.SilentLogger())

	host.TickJanitor(t.Context(), j)
	host.TickJanitor(t.Context(), j)
	got := ends.got()
	if len(got) != 2 || !strings.Contains(strings.Join(got, ","), string(expired[0].ID())+" expired") ||
		!strings.Contains(strings.Join(got, ","), string(expired[1].ID())+" expired") {
		t.Fatalf("ends = %v, want each expired session once, reason expired", got)
	}
	if _, err := store.GetByID(t.Context(), live.ID()); err != nil {
		t.Fatalf("the live session was touched: %v", err)
	}
}

// Review AUD N2-4: serve ends the expired sessions every interval and returns when its context ends
// (the bubble fails on a goroutine left behind).
func TestImpersonationJanitor_RunStopsWithTheServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := identitytest.NewImpersonationMemoryStore(time.Now)
		ends := &endLog{store: store}
		j := host.NewImpersonationJanitor(store, ends, hosttest.SilentLogger())
		expiring := janitorSession(t, store, time.Minute, time.Now()) // arch-test:wall-clock — the synctest bubble's fake clock
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			host.ServeJanitor(ctx, j)
			close(stopped)
		}()
		time.Sleep(time.Minute + host.ImpersonationJanitorInterval) // arch-test:wait-justified — fake time inside the synctest bubble: passes one interval at once
		synctest.Wait()
		if got := ends.got(); len(got) != 1 || got[0] != string(expiring.ID())+" expired" {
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
		if !ok || fd.Name.Name != "Run" || fd.Body == nil {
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

// Review AUD N2-4: main runs the impersonation janitor with the server, or no expired session is ever
// ended.
func TestImpersonationJanitor_MainRunsIt(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	if !mainRunsTheJanitor(t, string(src)) {
		t.Fatal("run does not run wiring.Janitor: no expired session would end")
	}
	// the negative fixture: the same scan over a run that forgot it
	if mainRunsTheJanitor(t, "package main\nfunc run() { g.Go(func() error { return srv.ListenAndServe() }) }\n") {
		t.Fatal("the scan found the janitor where there is none")
	}
}

// stalledEnds is a database that is down: each end takes two seconds whatever its context, and the
// first one stops the server (cancels the janitor's context).
type stalledEnds struct {
	endLog
	stop context.CancelFunc
}

func (s *stalledEnds) End(ctx context.Context, id string, why impersonation.EndReason) (bool, error) {
	s.stop()
	time.Sleep(2 * time.Second) // arch-test:wait-justified — fake time inside the synctest bubble: an end stalled on a down database
	return s.endLog.End(ctx, id, why)
}

// Review AUD N3-2: a tick stops between ends once its context is done, so shutdown is not held past its
// timeout by one stalled end after another.
func TestImpersonationJanitor_ATickStopsWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now() // arch-test:wall-clock — the synctest bubble's fake clock
		store := identitytest.NewImpersonationMemoryStore(time.Now)
		ctx, cancel := context.WithCancel(t.Context())
		ends := &stalledEnds{endLog: endLog{store: store}, stop: cancel}
		j := host.NewImpersonationJanitor(store, ends, hosttest.SilentLogger())
		for range 3 {
			janitorSession(t, store, time.Minute, start)
		}
		time.Sleep(2 * time.Minute) // arch-test:wait-justified — fake time inside the synctest bubble: the sessions expire
		began := time.Now()         // arch-test:wall-clock — the synctest bubble's fake clock
		host.TickJanitor(ctx, j)
		if took, got := time.Since(began), ends.got(); len(got) != 1 || took > 2*time.Second {
			t.Fatalf("tick ended %d sessions in %v after its context ended; want it to stop after the one in flight", len(got), took)
		}
	})
}
