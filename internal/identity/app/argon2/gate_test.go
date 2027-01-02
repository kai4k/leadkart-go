package argon2

import (
	"context"
	"errors"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// blockingGate returns a gate whose verify parks on release until the test lets it
// go, and a counter of how many verifies are inside the gate right now.
func blockingGate(size int, queue time.Duration) (g *Gate, release chan struct{}, inside *atomic.Int32, peak *atomic.Int32) {
	g = NewGate(size, queue)
	release = make(chan struct{})
	inside, peak = &atomic.Int32{}, &atomic.Int32{}
	g.verify = func(_, _ string) error {
		n := inside.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		<-release
		inside.Add(-1)
		return nil
	}
	return g, release, inside, peak
}

// waitFor yields until cond holds (a bounded number of scheduler turns, no
// stopwatch): the conditions are reached as soon as the goroutines under test run.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for range 50_000_000 {
		if cond() {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("gave up waiting for %s", what)
}

// Never more than size operations run at once, however many callers arrive.
func TestGate_NeverRunsMoreThanSizeOperationsAtOnce(t *testing.T) {
	t.Parallel()
	g, release, inside, peak := blockingGate(3, 30*time.Second)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := g.Verify(t.Context(), "p", "s"); err != nil {
				t.Errorf("verify: %v", err)
			}
		}()
	}
	waitFor(t, "three operations inside", func() bool { return inside.Load() == 3 })
	if got := inside.Load(); got != 3 {
		t.Fatalf("%d operations inside a 3-slot gate", got)
	}
	close(release)
	wg.Wait()
	if p := peak.Load(); p != 3 {
		t.Fatalf("peak concurrency %d, want exactly 3", p)
	}
}

// A caller that cannot get a slot within the queue timeout is refused with ErrBusy
// and does NO work: the injected hasher is never called for it.
func TestGate_QueueTimeoutRefusesWithErrBusyAndDoesNoWork(t *testing.T) {
	t.Parallel()
	g, release, inside, _ := blockingGate(1, 20*time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- g.Verify(t.Context(), "holder", "s") }()
	waitFor(t, "the holder inside", func() bool { return inside.Load() == 1 })

	var calls atomic.Int32
	g.verify = func(_, _ string) error { calls.Add(1); return nil }
	if err := g.Verify(t.Context(), "queued", "s"); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	if _, err := g.Hash(t.Context(), "queued"); !errors.Is(err, ErrBusy) {
		t.Fatalf("Hash err = %v, want ErrBusy", err)
	}
	if calls.Load() != 0 {
		t.Fatal("a refused caller still did the work")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A request whose context ends while queued leaves the queue with the context's
// error (the client is gone), not ErrBusy, and frees nothing it never held.
func TestGate_ContextEndsTheWait(t *testing.T) {
	t.Parallel()
	g, release, inside, _ := blockingGate(1, 30*time.Second)
	done := make(chan error, 1)
	go func() { done <- g.Verify(t.Context(), "holder", "s") }()
	waitFor(t, "the holder inside", func() bool { return inside.Load() == 1 })

	ctx, cancel := context.WithCancel(t.Context())
	res := make(chan error, 1)
	go func() { res <- g.Verify(ctx, "queued", "s") }()
	cancel()
	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	// Already-cancelled contexts never enter at all.
	if err := g.Verify(ctx, "late", "s"); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled err = %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// The slot the holder had is free again.
	g.verify = func(_, _ string) error { return nil }
	if err := g.Verify(t.Context(), "after", "s"); err != nil {
		t.Fatalf("slot leaked: %v", err)
	}
}

// A slot is returned when the operation fails or panics-free returns an error.
func TestGate_ReleasesTheSlotWhenTheOperationFails(t *testing.T) {
	t.Parallel()
	g := NewGate(1, 20*time.Millisecond)
	g.verify = func(_, _ string) error { return ErrMismatch }
	for range 5 {
		if err := g.Verify(t.Context(), "p", "s"); !errors.Is(err, ErrMismatch) {
			t.Fatalf("err = %v, want the operation's own error", err)
		}
	}
}

// A nil gate is unbounded (tests, tools) and still does the real work.
func TestGate_NilIsUnboundedAndWorks(t *testing.T) {
	t.Parallel()
	var g *Gate
	h, err := g.Hash(t.Context(), "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Verify(t.Context(), "correct horse battery staple", h); err != nil {
		t.Fatalf("verify own hash: %v", err)
	}
	if err := g.Verify(t.Context(), "wrong", h); !errors.Is(err, ErrMismatch) {
		t.Fatalf("wrong password err = %v", err)
	}
	if g.Size() != 0 {
		t.Fatal("nil gate has no size")
	}
}

func TestNewGate_RejectsNonsense(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]func(){
		"zero size":    func() { NewGate(0, time.Second) },
		"zero timeout": func() { NewGate(1, 0) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: want a panic", name)
				}
			}()
			f()
		}()
	}
}

// blockingGateWith is blockingGate over a gate built with options.
func blockingGateWith(size int, queue time.Duration, opts ...GateOption) (g *Gate, release chan struct{}, inside *atomic.Int32) {
	g = NewGate(size, queue, opts...)
	release = make(chan struct{})
	inside = &atomic.Int32{}
	g.verify = func(_, _ string) error {
		inside.Add(1)
		<-release
		inside.Add(-1)
		return nil
	}
	return g, release, inside
}

// Owner rule (2026-11-29, no per-address limit on sign-in): the client ADDRESS bounds
// nothing. Forty people behind one office address get slots up to the process-wide
// pool, while one PERSON holds at most their own share and the next check of that
// person waits its turn (here, with no line, is refused).
func TestGate_AnAddressIsNotBoundedButAPersonIs(t *testing.T) {
	t.Parallel()
	g, release, inside := blockingGateWith(40, 30*time.Second, WithPerPerson(1), WithMaxWaiting(0))
	office := WithClient(t.Context(), "198.51.100.1")
	var wg sync.WaitGroup
	for i := range 40 {
		ctx := WithPerson(office, "person-"+string(rune('A'+i%26))+string(rune('a'+i/26)))
		wg.Go(func() {
			if err := g.Verify(ctx, "p", "s"); err != nil {
				t.Errorf("person %d behind the office address: %v", i, err)
			}
		})
	}
	waitFor(t, "forty people of one address inside", func() bool { return inside.Load() == 40 })
	if err := g.Verify(WithPerson(office, "person-Aa"), "p", "s"); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second check of one person = %v, want ErrBusy (no line here)", err)
	}
	close(release)
	wg.Wait()
	if n := g.trackedPeople(); n != 0 {
		t.Fatalf("%d people still tracked", n)
	}
}

// One person key holds at most perPerson slots; with no line of its own (WithMaxWaiting(0)) the next is
// refused at once with ErrBusy, BEFORE it queues, so one person cannot also fill the
// queue; another person is untouched; and the bookkeeping map is empty when all are done.
func TestGate_OnePersonCannotHoldMoreThanTheirShare(t *testing.T) {
	t.Parallel()
	g, release, inside := blockingGateWith(8, 30*time.Second, WithPerPerson(2), WithMaxWaiting(0))
	ctxA := WithPerson(t.Context(), "person-a")
	ctxB := WithPerson(t.Context(), "person-b")

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := g.Verify(ctxA, "p", "s"); err != nil {
				t.Errorf("verify: %v", err)
			}
		})
	}
	waitFor(t, "two operations of person A inside", func() bool { return inside.Load() == 2 })

	// Refused immediately (the queue timeout is 30 s: a wait would hang the test).
	if err := g.Verify(ctxA, "p", "s"); !errors.Is(err, ErrBusy) {
		t.Fatalf("third operation of one person = %v, want ErrBusy", err)
	}
	if got := inside.Load(); got != 2 {
		t.Fatalf("%d inside after the refused call, want 2", got)
	}
	// Another person is not affected.
	wg.Go(func() {
		if err := g.Verify(ctxB, "p", "s"); err != nil {
			t.Errorf("person B: %v", err)
		}
	})
	waitFor(t, "person B inside", func() bool { return inside.Load() == 3 })

	close(release)
	wg.Wait()
	if n := g.trackedPeople(); n != 0 {
		t.Fatalf("%d person keys still tracked after every operation finished", n)
	}
	// And the person can work again.
	if err := g.Verify(ctxA, "p", "s"); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

// A refused (per-person) call does not leave a count behind: refuse many, then the
// person's own one releases and the map is empty.
func TestGate_RefusalsDoNotLeakPersonCounts(t *testing.T) {
	t.Parallel()
	g, release, inside := blockingGateWith(8, 30*time.Second, WithPerPerson(1), WithMaxWaiting(0))
	ctx := WithPerson(t.Context(), "k")
	var wg sync.WaitGroup
	wg.Go(func() { _ = g.Verify(ctx, "p", "s") })
	waitFor(t, "holder inside", func() bool { return inside.Load() == 1 })
	for range 50 {
		if err := g.Verify(ctx, "p", "s"); !errors.Is(err, ErrBusy) {
			t.Fatalf("got %v, want ErrBusy", err)
		}
	}
	close(release)
	wg.Wait()
	if n := g.trackedPeople(); n != 0 {
		t.Fatalf("%d keys tracked", n)
	}
}

// With anonymous load saturating the anonymous share, authenticated work still gets
// a slot; anonymous work is refused (queue timeout) while the reserved slots stay free.
func TestGate_AuthenticatedWorkKeepsItsReservedShare(t *testing.T) {
	t.Parallel()
	const size, reserved = 4, 2
	g, release, inside := blockingGateWith(size, 20*time.Millisecond, WithReserved(reserved))

	var wg sync.WaitGroup
	for range size - reserved {
		wg.Go(func() { _ = g.Verify(t.Context(), "p", "s") })
	}
	waitFor(t, "the anonymous share inside", func() bool { return inside.Load() == size-reserved })

	// The anonymous share is full: more anonymous work is refused although slots are free.
	if err := g.Verify(t.Context(), "p", "s"); !errors.Is(err, ErrBusy) {
		t.Fatalf("anonymous work beyond its share = %v, want ErrBusy", err)
	}
	// Authenticated work gets in, as many as are reserved.
	auth := WithAuthenticated(t.Context())
	for range reserved {
		wg.Go(func() {
			if err := g.Verify(auth, "p", "s"); err != nil {
				t.Errorf("authenticated: %v", err)
			}
		})
	}
	waitFor(t, "the reserved slots used", func() bool { return inside.Load() == size })
	// Everything is taken now: even authenticated work is refused.
	if err := g.Verify(auth, "p", "s"); !errors.Is(err, ErrBusy) {
		t.Fatalf("authenticated work on a full gate = %v, want ErrBusy", err)
	}
	close(release)
	wg.Wait()
}

// Anonymous callers that give up (context done) while queued return their anonymous
// place: a later anonymous call is not starved by the leak.
func TestGate_AGivenUpWaiterReturnsItsPlaces(t *testing.T) {
	t.Parallel()
	g, release, inside := blockingGateWith(2, 30*time.Second, WithReserved(1), WithPerPerson(2))
	var wg sync.WaitGroup
	wg.Go(func() { _ = g.Verify(WithPerson(t.Context(), "a"), "p", "s") })
	waitFor(t, "holder inside", func() bool { return inside.Load() == 1 })

	ctx, cancel := context.WithCancel(WithPerson(t.Context(), "b"))
	done := make(chan error, 1)
	go func() { done <- g.Verify(ctx, "p", "s") }()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if n := g.trackedPeople(); n != 1 {
		t.Fatalf("%d people tracked, want only the holder", n)
	}
	close(release)
	wg.Wait()
	if err := g.Verify(t.Context(), "p", "s"); err != nil {
		t.Fatalf("anonymous call after the waiter left: %v", err)
	}
}

// The launch gate watches the password-work gate (review PSR-I1): how many checks hold
// a slot, how many wait for one, and how many were refused (each a 503). A sign-in
// flood shows as a rising queue and refusals before it shows as an outage.
//
// The gate runs on synctest's virtual clock: the second check's queue timeout cannot
// expire while the test reads the gauges, however long the scheduler leaves this
// goroutine off the CPU (with the wall clock, 50 ms of preemption between "queued" and
// the read was enough to see the queue already empty).
func TestGate_ReportsSlotsInUseTheQueueAndRefusals(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		g := NewGate(1, 50*time.Millisecond, WithMeter(provider.Meter("test")))

		release, err := g.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		refused := make(chan error, 1)
		go func() {
			_, err := g.Acquire(WithPerson(t.Context(), "second"))
			refused <- err
		}()
		synctest.Wait() // the second check is parked in the queue; virtual time has not moved
		if inUse, waiting := gaugesOf(t, reader); inUse != 1 || waiting != 1 {
			t.Fatalf("in use %d, waiting %d; want 1 and 1", inUse, waiting)
		}
		if err := <-refused; !errors.Is(err, ErrBusy) {
			t.Fatalf("second check: %v, want ErrBusy after the queue timeout", err)
		}
		release()
		if busy := busyOf(t, reader); busy != 1 {
			t.Fatalf("refusals counted %d, want 1", busy)
		}
		if inUse, waiting := gaugesOf(t, reader); inUse != 0 || waiting != 0 {
			t.Fatalf("after release: in use %d, waiting %d; want 0 and 0", inUse, waiting)
		}
	})
}

func collect(t *testing.T, reader *sdkmetric.ManualReader) metricdata.ResourceMetrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	return rm
}

func gaugesOf(t *testing.T, reader *sdkmetric.ManualReader) (inUse, waiting int64) {
	t.Helper()
	for _, sm := range collect(t, reader).ScopeMetrics {
		for _, m := range sm.Metrics {
			g, ok := m.Data.(metricdata.Gauge[int64])
			if !ok || len(g.DataPoints) == 0 {
				continue
			}
			switch m.Name {
			case "leadkart.identity.argon2.in_use":
				inUse = g.DataPoints[0].Value
			case "leadkart.identity.argon2.waiting":
				waiting = g.DataPoints[0].Value
			}
		}
	}
	return inUse, waiting
}

func busyOf(t *testing.T, reader *sdkmetric.ManualReader) int64 {
	t.Helper()
	var n int64
	for _, sm := range collect(t, reader).ScopeMetrics {
		for _, m := range sm.Metrics {
			if s, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "leadkart.identity.argon2.busy" {
				for _, dp := range s.DataPoints {
					n += dp.Value
				}
			}
		}
	}
	return n
}

// orderedGate is a gate whose verify announces the password it works for on entered
// and then parks until that password's own latch is closed, so a test releases the
// operations one by one and observes the order they ran in.
type orderedGate struct {
	*Gate
	entered chan string
	mu      sync.Mutex
	latch   map[string]chan struct{}
	calls   atomic.Int32
}

func newOrderedGate(size int, queue time.Duration, opts ...GateOption) *orderedGate {
	o := &orderedGate{Gate: NewGate(size, queue, opts...), entered: make(chan string, 64), latch: map[string]chan struct{}{}} // arch-test:bounded-justified test fixture; at most a few dozen announcements
	o.verify = func(pw, _ string) error {
		o.calls.Add(1)
		o.entered <- pw
		<-o.latchFor(pw)
		return nil
	}
	return o
}

func (o *orderedGate) latchFor(pw string) chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.latch[pw] == nil {
		o.latch[pw] = make(chan struct{})
	}
	return o.latch[pw]
}

func (o *orderedGate) let(pw string) { close(o.latchFor(pw)) }

func (o *orderedGate) start(wg *sync.WaitGroup, ctx context.Context, pw string, res chan<- error) {
	wg.Go(func() { res <- o.Verify(ctx, pw, "s") })
}

// A person's excess operations wait for its running ones instead of failing: with a
// share of two, the third and the fourth queue and then run, in arrival order.
func TestGate_ExcessOperationsOfOnePersonWaitTheirTurnInOrder(t *testing.T) {
	t.Parallel()
	o := newOrderedGate(8, 30*time.Second, WithPerPerson(2))
	ctx := WithPerson(t.Context(), "198.51.100.1")
	res := make(chan error, 8)
	var wg sync.WaitGroup
	o.start(&wg, ctx, "p1", res)
	o.start(&wg, ctx, "p2", res)
	got := []string{<-o.entered, <-o.entered}
	o.start(&wg, ctx, "p3", res)
	waitFor(t, "p3 queued", func() bool { return o.waiting("198.51.100.1") == 1 })
	o.start(&wg, ctx, "p4", res)
	waitFor(t, "p4 queued", func() bool { return o.waiting("198.51.100.1") == 2 })
	if len(o.entered) != 0 {
		t.Fatal("a queued operation ran before a place was free")
	}
	o.let(got[0])
	got = append(got, <-o.entered)
	o.let(got[1])
	got = append(got, <-o.entered)
	if got[2] != "p3" || got[3] != "p4" {
		t.Fatalf("queued operations ran as %v, want p3 then p4", got[2:])
	}
	o.let("p3")
	o.let("p4")
	wg.Wait()
	close(res)
	for err := range res {
		if err != nil {
			t.Fatalf("an operation failed: %v", err)
		}
	}
	if n := o.trackedPeople(); n != 0 {
		t.Fatalf("%d person keys tracked after everything finished", n)
	}
}

// At most 8 operations wait per person: 2 running + 8 waiting are served, the 11th is
// refused at once (the queue timeout is 30 s: a wait would hang the test). Another
// person is served meanwhile.
func TestGate_APersonBeyondTheWaitingBoundIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	o := newOrderedGate(16, 30*time.Second, WithPerPerson(2))
	ctx := WithPerson(t.Context(), "A")
	res := make(chan error, 16)
	var wg sync.WaitGroup
	names := []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9", "a10"}
	for i, n := range names {
		o.start(&wg, ctx, n, res)
		if i >= 2 {
			waitFor(t, n+" queued", func() bool { return o.waiting("A") == i-1 })
		}
	}
	if err := o.Verify(ctx, "a11", "s"); !errors.Is(err, ErrBusy) {
		t.Fatalf("the 11th operation of one person = %v, want ErrBusy", err)
	}
	if got := o.waiting("A"); got != 8 {
		t.Fatalf("%d waiting, want 8", got)
	}
	// Another person is not affected by A's queue.
	bres := make(chan error, 1)
	o.start(&wg, WithPerson(t.Context(), "B"), "b1", bres)
	waitFor(t, "b1 entered", func() bool { return o.calls.Load() >= 3 })
	o.let("b1")
	if err := <-bres; err != nil {
		t.Fatalf("person B: %v", err)
	}
	for _, n := range names {
		o.let(n)
	}
	wg.Wait()
	close(res)
	for err := range res {
		if err != nil {
			t.Fatalf("a queued operation failed: %v", err)
		}
	}
	if n := o.trackedPeople(); n != 0 {
		t.Fatalf("%d person keys tracked", n)
	}
}

// A waiter whose context ends leaves the queue with the context's error and its place
// can be taken by the next caller.
func TestGate_AWaiterWhoseContextEndsFreesItsPlace(t *testing.T) {
	t.Parallel()
	o := newOrderedGate(16, 30*time.Second, WithPerPerson(1))
	ctx := WithPerson(t.Context(), "A")
	res := make(chan error, 16)
	var wg sync.WaitGroup
	o.start(&wg, ctx, "run", res)
	<-o.entered
	var cancels []context.CancelFunc
	for i := range 8 {
		c, cancel := context.WithCancel(ctx)
		cancels = append(cancels, cancel)
		o.start(&wg, c, "w"+string(rune('0'+i)), res)
		waitFor(t, "waiter queued", func() bool { return o.waiting("A") == i+1 })
	}
	if err := o.Verify(ctx, "full", "s"); !errors.Is(err, ErrBusy) {
		t.Fatalf("a full queue = %v, want ErrBusy", err)
	}
	cancels[3]()
	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter = %v, want context.Canceled", err)
	}
	waitFor(t, "a place freed", func() bool { return o.waiting("A") == 7 })
	late := make(chan error, 1)
	o.start(&wg, ctx, "late", late)
	waitFor(t, "the freed place taken", func() bool { return o.waiting("A") == 8 })
	for _, c := range cancels {
		c()
	}
	// releasing earlier can hand the slot to a cancelled waiter, which then parks on a latch nobody opens
	waitFor(t, "the cancelled waiters gone", func() bool { return o.waiting("A") == 1 })
	o.let("run")
	o.let("late")
	wg.Wait()
	if n := o.trackedPeople(); n != 0 {
		t.Fatalf("%d person keys tracked after everyone left", n)
	}
}

// A waiter that cannot start within the queue timeout is refused with ErrBusy and does
// NO password work; the operations that were running are unaffected.
func TestGate_AWaiterThatTimesOutIsRefusedWithoutWork(t *testing.T) {
	t.Parallel()
	o := newOrderedGate(8, 30*time.Millisecond, WithPerPerson(2))
	ctx := WithPerson(t.Context(), "A")
	res := make(chan error, 4)
	var wg sync.WaitGroup
	o.start(&wg, ctx, "p1", res)
	o.start(&wg, ctx, "p2", res)
	<-o.entered
	<-o.entered
	if err := o.Verify(ctx, "p3", "s"); !errors.Is(err, ErrBusy) {
		t.Fatalf("a waiter past the queue timeout = %v, want ErrBusy", err)
	}
	if got := o.calls.Load(); got != 2 {
		t.Fatalf("%d operations did work, want only the two running ones", got)
	}
	if got := o.waiting("A"); got != 0 {
		t.Fatalf("%d still waiting after the timeout", got)
	}
	o.let("p1")
	o.let("p2")
	wg.Wait()
	if n := o.trackedPeople(); n != 0 {
		t.Fatalf("%d person keys tracked", n)
	}
}
