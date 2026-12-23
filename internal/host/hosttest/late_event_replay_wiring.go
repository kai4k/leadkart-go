//go:build integration

package hosttest

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
)

// gates holds named handlers behind a gate: while a gate is closed the handler waits for
// its attempt timeout and fails with it, the way a handler stuck behind a lock does.
type gates struct {
	mu    sync.Mutex
	state map[string]*atomic.Bool
}

func NewGates(names ...string) *gates {
	g := &gates{state: map[string]*atomic.Bool{}}
	for _, n := range names {
		g.state[n] = &atomic.Bool{}
	}
	return g
}

func (g *gates) Set(open bool, names ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, n := range names {
		g.state[n].Store(open)
	}
}

func (g *gates) Wrap(h cqrs.EventHandler) cqrs.EventHandler {
	g.mu.Lock()
	open := g.state[h.HandlerName()]
	g.mu.Unlock()
	if open == nil {
		return h
	}
	return gatedHandler{EventHandler: h, open: open}
}

type gatedHandler struct {
	cqrs.EventHandler
	open *atomic.Bool
}

func (g gatedHandler) Handle(ctx context.Context, event any) error {
	if !g.open.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	return g.EventHandler.Handle(ctx, event)
}
