package argon2

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// ErrBusy is returned when a password operation could not start within the
// queue timeout because every slot of the [Gate] was taken, or because the person
// already has their share of operations running and a full line of their own waiting.
// The HTTP layer maps it to 503 + Retry-After, the same answer on every login branch.
var ErrBusy = errors.New("argon2: too many concurrent password operations")

// Class says who is asking for password work. Anonymous work (login, tenant
// registration) can be started by anyone, so it may use only part of the gate;
// authenticated work (change-password, create user, a reset confirmation with a
// valid token) is work somebody who proved who they are asked for, and keeps a share
// of the gate that anonymous load cannot take.
type Class int

const (
	// Anonymous is the default for a context that says nothing.
	Anonymous Class = iota
	// Authenticated work may use every slot, including the reserved ones.
	Authenticated
)

type ctxKey int

const (
	classKey ctxKey = iota
	clientKey
	personKey
)

// WithAuthenticated marks ctx as asking for [Authenticated] work. Handlers call
// it only after the caller proved who they are (a verified token, a valid reset
// token).
func WithAuthenticated(ctx context.Context) context.Context {
	return context.WithValue(ctx, classKey, Authenticated)
}

// WithClient names the client the request comes from (the address, IPv6 masked to
// its /64). The gate does NOT bound work by it (owner decision 2026-11-29: no
// per-address limit on sign-in); it is the request's name for the caller that the
// refresh grace replay binds a consumed token to ([ClientFrom]).
func WithClient(ctx context.Context, key string) context.Context {
	if key == "" {
		return ctx
	}
	return context.WithValue(ctx, clientKey, key)
}

// WithPerson names whose credential the work checks: for a login, a key of the
// canonical email (the same for an unknown, a known or a malformed address, so the
// bound says nothing about which exist). The gate allows each person a bounded number
// of operations at once (see [WithPerPerson]); a context without a person (a worker,
// a command-line tool, the other password commands) is bounded by the pool alone.
func WithPerson(ctx context.Context, key string) context.Context {
	if key == "" {
		return ctx
	}
	return context.WithValue(ctx, personKey, key)
}

// ClientFrom returns the client key [WithClient] stored in ctx ("" when there is
// none: a worker, a command-line tool, a test). It is the request context's name for
// the caller (the rate-limit key: the verified forwarded address, IPv6 per /64), so
// a command that needs "the same client as before" (the refresh grace replay) reads
// it here instead of reading headers.
func ClientFrom(ctx context.Context) string { return clientOf(ctx) }

func classOf(ctx context.Context) Class {
	if c, ok := ctx.Value(classKey).(Class); ok {
		return c
	}
	return Anonymous
}

func clientOf(ctx context.Context) string {
	k, _ := ctx.Value(clientKey).(string)
	return k
}

func personOf(ctx context.Context) string {
	k, _ := ctx.Value(personKey).(string)
	return k
}

// Gate bounds how many Argon2id operations run at once in this process.
//
// Each hash or verify allocates [Memory] KiB (about 19 MiB) for its whole
// duration, so memory is proportional to concurrency: the API container's 1 GiB
// limit is reached by roughly fifty simultaneous logins, and anonymous login is
// reachable by anyone. The Gate is a counting semaphore (size slots); a caller
// that cannot get a slot within queueTimeout (or whose request context ends
// first) gets [ErrBusy] / the context error and does no work.
//
// Two more bounds keep one source from starving everyone. Per person (owner decision
// 2026-11-29, which replaced the per-address bound of fix rounds 12 and 13: no
// per-address limit on sign-in, so an office or a carrier's shared address is never
// one queue): a person key ([WithPerson]) holds at most perPerson SLOTS at once. Its
// further operations do not fail at once: they wait in a per-person FIFO line, at
// most maxWaiting places long, within the same queue timeout and never past the
// request's context. A person whose line is full is refused at once with [ErrBusy]
// before it takes a place. Per class: anonymous work can use at most size-reserved
// slots, so authenticated work always finds one. Everyone else waits for the pool:
// many people from one address simply share it with everyone, in arrival order.
//
// A nil *Gate runs without a bound; it exists for tests and command-line tools.
// Production wiring (cmd/api) passes the configured one to every handler that
// hashes or verifies, and a wiring test saturates it to prove each such command
// refuses with [ErrBusy].
type Gate struct {
	slots        chan struct{}
	anon         chan struct{} // nil when nothing is reserved
	queueTimeout time.Duration
	perPerson    int // 0 = unlimited
	maxWaiting   int // places in one person's line

	mu     sync.Mutex
	people map[string]*personState // person keys with an operation running or waiting; deleted at zero

	// waitingNow counts the operations inside Acquire that hold no slot yet (the
	// queue); busy counts the refusals (each a 503). See [WithMeter].
	waitingNow atomic.Int64
	busy       metric.Int64Counter

	// hash and verify are the work under the gate; tests swap them for blocking
	// fakes so the bound is observed with barriers, not stopwatches.
	hash   func(password string) (string, error)
	verify func(password, stored string) error
}

// GateOption tunes a [Gate].
type GateOption func(*Gate)

// DefaultMaxWaiting is the length of one person's line when [WithMaxWaiting] is not
// given.
const DefaultMaxWaiting = 8

// WithPerPerson bounds the slots one person key holds at once; their further
// operations wait their turn (see [WithMaxWaiting]).
func WithPerPerson(n int) GateOption {
	return func(g *Gate) { g.perPerson = n }
}

// WithMaxWaiting sets how many operations of one person key may wait behind their
// running ones; the next is refused at once. 0 means no waiting.
func WithMaxWaiting(n int) GateOption {
	return func(g *Gate) { g.maxWaiting = n }
}

// WithMeter reports the gate through m (review PSR-I1, the production checklist's
// launch-gate monitoring): leadkart.identity.argon2.in_use (slots held),
// leadkart.identity.argon2.waiting (checks queued for a slot or in a person's line)
// and leadkart.identity.argon2.busy (refusals, each a 503 service_busy, by class). A
// sign-in flood shows as a rising queue and refusals before it shows as an outage.
// An instrument that cannot be created is skipped: metrics never fail the gate.
func WithMeter(m metric.Meter) GateOption {
	return func(g *Gate) {
		if busy, err := m.Int64Counter("leadkart.identity.argon2.busy",
			metric.WithDescription("Password checks refused because the gate stayed full for the queue timeout or the person's line was full (each answered 503 service_busy), by class.")); err == nil {
			g.busy = busy
		}
		inUse, err1 := m.Int64ObservableGauge("leadkart.identity.argon2.in_use",
			metric.WithDescription("Argon2id slots held right now (out of LEADKART_ARGON2__MAX_CONCURRENT)."))
		waiting, err2 := m.Int64ObservableGauge("leadkart.identity.argon2.waiting",
			metric.WithDescription("Password checks waiting for a slot or in a person's line right now."))
		if err1 != nil || err2 != nil {
			return
		}
		_, _ = m.RegisterCallback(func(_ context.Context, o metric.Observer) error { // arch-test:ignore-err - metrics never fail the gate
			o.ObserveInt64(inUse, int64(len(g.slots)))
			o.ObserveInt64(waiting, g.waitingNow.Load())
			return nil
		}, inUse, waiting)
	}
}

// refused counts a refusal of class when it is [ErrBusy] and returns err.
func (g *Gate) refused(ctx context.Context, class Class, err error) error {
	if g.busy != nil && errors.Is(err, ErrBusy) {
		name := "anonymous"
		if class == Authenticated {
			name = "authenticated"
		}
		g.busy.Add(ctx, 1, metric.WithAttributes(attribute.String("class", name)))
	}
	return err
}

// personState is the bookkeeping of one person key.
type personState struct {
	running int       // slots held (a grant to a waiter keeps the count)
	waiters []*waiter // FIFO
}

// waiter is one queued operation; granted is set under the gate's lock when a
// finishing operation hands its slot over.
type waiter struct {
	ready   chan struct{}
	granted bool
}

// WithReserved keeps n of the slots for [Authenticated] work.
func WithReserved(n int) GateOption {
	return func(g *Gate) {
		if n > 0 {
			g.anon = make(chan struct{}, cap(g.slots)-n) // arch-test:bounded-justified size - reserved, both configured and validated (0 <= reserved < size)
		}
	}
}

// NewGate returns a gate with size slots. size must be at least 1 and
// queueTimeout positive; a reservation must leave at least one anonymous slot.
func NewGate(size int, queueTimeout time.Duration, opts ...GateOption) *Gate {
	if size < 1 {
		panic("argon2: NewGate size must be >= 1")
	}
	if queueTimeout <= 0 {
		panic("argon2: NewGate queueTimeout must be positive")
	}
	g := &Gate{slots: make(chan struct{}, size), queueTimeout: queueTimeout, people: map[string]*personState{}, maxWaiting: DefaultMaxWaiting, hash: Hash, verify: Verify} // arch-test:bounded-justified size is the configured slot count (1..64, validated by config.Validate); the channel is the semaphore itself
	for _, o := range opts {
		o(g)
	}
	if g.anon != nil && cap(g.anon) < 1 {
		panic("argon2: NewGate reserved must be < size")
	}
	return g
}

// Size is the number of slots.
func (g *Gate) Size() int {
	if g == nil {
		return 0
	}
	return cap(g.slots)
}

// Acquire takes a slot, waiting at most the queue timeout and never past ctx, and
// returns the function that gives it back. Hash and Verify use it; it is exported
// so a wiring test can saturate the real gate. The person and class come from ctx
// ([WithPerson], [WithAuthenticated]).
//
// A person at their slot cap waits in their own line first (a full line is refused
// at once); then the class's place and a slot are taken. One timer covers all of it.
func (g *Gate) Acquire(ctx context.Context) (release func(), err error) {
	if g == nil {
		return func() {}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.waitingNow.Add(1)
	defer g.waitingNow.Add(-1)
	timer := time.NewTimer(g.queueTimeout)
	defer timer.Stop()
	class := classOf(ctx)
	dropPerson, err := g.admitPerson(ctx, personOf(ctx), timer)
	if err != nil {
		return nil, g.refused(ctx, class, err)
	}
	dropSlots, err := g.takeSlots(ctx, class, timer)
	if err != nil {
		dropPerson()
		return nil, g.refused(ctx, class, err)
	}
	return func() {
		dropSlots()
		dropPerson()
	}, nil
}

// admitPerson gives the person one of their slots, waiting in their FIFO line when
// they hold the cap, or refuses when the line is full. The map holds only people
// with an operation running or waiting: an entry is deleted when both are gone, so
// memory is bounded by the requests in flight (and each line by maxWaiting).
func (g *Gate) admitPerson(ctx context.Context, key string, timer *time.Timer) (drop func(), err error) {
	if g.perPerson <= 0 || key == "" {
		return func() {}, nil
	}
	g.mu.Lock()
	st := g.people[key]
	if st == nil {
		st = &personState{}
		g.people[key] = st
	}
	if st.running < g.perPerson {
		st.running++
		g.mu.Unlock()
		return func() { g.dropPerson(key) }, nil
	}
	if len(st.waiters) >= g.maxWaiting {
		g.mu.Unlock()
		return nil, ErrBusy
	}
	w := &waiter{ready: make(chan struct{})}
	st.waiters = append(st.waiters, w)
	g.mu.Unlock()

	var cause error
	select {
	case <-w.ready:
		return func() { g.dropPerson(key) }, nil
	case <-timer.C:
		cause = ErrBusy
	case <-ctx.Done():
		cause = ctx.Err()
	}
	g.mu.Lock()
	if w.granted { // the hand-over won the race: we hold a slot, pass it on
		g.mu.Unlock()
		g.dropPerson(key)
		return nil, cause
	}
	st = g.people[key]
	for i, x := range st.waiters {
		if x == w {
			st.waiters = append(st.waiters[:i], st.waiters[i+1:]...)
			break
		}
	}
	g.forgetIfIdle(key, st)
	g.mu.Unlock()
	return nil, cause
}

// dropPerson gives a slot back: to the first waiter of the key when there is one
// (the count stays), else it lowers the count.
func (g *Gate) dropPerson(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.people[key]
	if len(st.waiters) > 0 {
		w := st.waiters[0]
		st.waiters = st.waiters[1:]
		w.granted = true
		close(w.ready)
		return
	}
	st.running--
	g.forgetIfIdle(key, st)
}

func (g *Gate) forgetIfIdle(key string, st *personState) {
	if st.running == 0 && len(st.waiters) == 0 {
		delete(g.people, key)
	}
}

// trackedPeople is the number of person keys with an operation running or waiting.
func (g *Gate) trackedPeople() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.people)
}

// waiting is the number of operations of key queued behind its running ones.
func (g *Gate) waiting(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if st := g.people[key]; st != nil {
		return len(st.waiters)
	}
	return 0
}

// takeSlots acquires the class's place (anonymous work first takes one of the
// size-reserved anonymous places) and then a slot, both within the one queue
// timeout.
func (g *Gate) takeSlots(ctx context.Context, class Class, timer *time.Timer) (drop func(), err error) {
	var drops []func()
	undo := func() {
		for i := len(drops) - 1; i >= 0; i-- {
			drops[i]()
		}
	}
	if class == Anonymous && g.anon != nil {
		if err := take(ctx, g.anon, timer); err != nil {
			return nil, err
		}
		drops = append(drops, func() { <-g.anon })
	}
	if err := take(ctx, g.slots, timer); err != nil {
		undo()
		return nil, err
	}
	drops = append(drops, func() { <-g.slots })
	return undo, nil
}

// take puts one token in sem: at once when there is room (no timer wait), else
// waiting for the shared timer or the request's end.
func take(ctx context.Context, sem chan struct{}, timer *time.Timer) error {
	select {
	case sem <- struct{}{}:
		return nil
	default:
	}
	select {
	case sem <- struct{}{}:
		return nil
	case <-timer.C:
		return ErrBusy
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Hash is [Hash] under the gate.
func (g *Gate) Hash(ctx context.Context, password string) (string, error) {
	release, err := g.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	if g == nil {
		return Hash(password)
	}
	return g.hash(password)
}

// VerifyHeld is [Verify] for a caller that already holds a slot from [Gate.Acquire]
// (the login takes the slot before it registers the attempt and verifies inside it).
func (g *Gate) VerifyHeld(password, stored string) error {
	if g == nil {
		return Verify(password, stored)
	}
	return g.verify(password, stored)
}

// Verify is [Verify] under the gate.
func (g *Gate) Verify(ctx context.Context, password, stored string) error {
	release, err := g.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	if g == nil {
		return Verify(password, stored)
	}
	return g.verify(password, stored)
}
