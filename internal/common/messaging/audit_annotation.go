package messaging

import (
	"context"
	"slices"
	"sync"

	"github.com/leadkart/leadkart-go/internal/common/audit"
)

// auditSlotKey is the context key of a message's audit slot.
type auditSlotKey struct{}

// auditSlot holds what the handler of one message told the audit row, one entry per attempt. The handler may
// run on another goroutine than the middleware (the attempt timeout), so it is guarded.
type auditSlot struct {
	mu       sync.Mutex
	handler  string
	attempts []audit.Changes
}

// withAuditSlot returns ctx carrying a fresh slot, and the slot.
func withAuditSlot(ctx context.Context) (context.Context, *auditSlot) {
	s := &auditSlot{}
	return context.WithValue(ctx, auditSlotKey{}, s), s
}

// read returns the row's payload, the zero one when the handler annotated nothing.
func (s *auditSlot) read() audit.Payload {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.attempts) == 0 {
		return audit.Payload{}
	}
	return audit.NewPayload(audit.Handled{Handler: s.handler, Attempts: slices.Clone(s.attempts)})
}

// AnnotateAudit tells the audit row of the message being handled what the handler did: the row's payload
// becomes {"handler": handler, "attempts": [details, ...]}, so a subscriber's row names the handler (two
// modules consume one message and write one row each) and what it changed (the ids). Every call adds one
// entry: the router retries a failed delivery and writes one row for all its attempts, so an attempt that
// committed some records and then failed keeps its ids beside the attempt that finished. A context outside
// AuditMiddleware ignores the call: the audit row never fails the handler.
func AnnotateAudit(ctx context.Context, handler string, changes audit.Changes) {
	s, ok := ctx.Value(auditSlotKey{}).(*auditSlot)
	if !ok {
		return
	}
	s.mu.Lock()
	s.handler = handler
	s.attempts = append(s.attempts, changes)
	s.mu.Unlock()
}

// CaptureAudit returns ctx with an audit slot and a func that reads what the handler annotated: the way a
// handler's unit test sees what its audit row would carry, without the router.
func CaptureAudit(ctx context.Context) (context.Context, func() []byte) {
	ctx, s := withAuditSlot(ctx)
	return ctx, func() []byte { return s.read().JSON() }
}
