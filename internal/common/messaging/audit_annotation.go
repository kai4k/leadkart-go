package messaging

import (
	"context"
	"encoding/json"
	"sync"
)

// auditSlotKey is the context key of a message's audit slot.
type auditSlotKey struct{}

// auditSlot holds what the handler of one message told the audit row, one entry per attempt. The handler may
// run on another goroutine than the middleware (the attempt timeout), so it is guarded.
type auditSlot struct {
	mu       sync.Mutex
	handler  string
	attempts []json.RawMessage
}

// withAuditSlot returns ctx carrying a fresh slot, and the slot.
func withAuditSlot(ctx context.Context) (context.Context, *auditSlot) {
	s := &auditSlot{}
	return context.WithValue(ctx, auditSlotKey{}, s), s
}

// read returns the row's payload, or nil when the handler annotated nothing.
func (s *auditSlot) read() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.attempts) == 0 {
		return nil
	}
	b, err := json.Marshal(struct {
		Handler  string            `json:"handler"`
		Attempts []json.RawMessage `json:"attempts"`
	}{Handler: s.handler, Attempts: s.attempts})
	if err != nil {
		return nil
	}
	return b
}

// AnnotateAudit tells the audit row of the message being handled what the handler did: the row's payload
// becomes {"handler": handler, "attempts": [details, ...]}, so a subscriber's row names the handler (two
// modules consume one message and write one row each) and what it changed (the ids). Every call adds one
// entry: the router retries a failed delivery and writes one row for all its attempts, so an attempt that
// committed some records and then failed keeps its ids beside the attempt that finished. details must marshal
// to JSON; one that does not is left out, and a context outside AuditMiddleware ignores the call: the audit
// row never fails the handler.
func AnnotateAudit(ctx context.Context, handler string, details any) {
	s, ok := ctx.Value(auditSlotKey{}).(*auditSlot)
	if !ok {
		return
	}
	b, err := json.Marshal(details)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.handler = handler
	s.attempts = append(s.attempts, b)
	s.mu.Unlock()
}

// CaptureAudit returns ctx with an audit slot and a func that reads what the handler annotated: the way a
// handler's unit test sees what its audit row would carry, without the router.
func CaptureAudit(ctx context.Context) (context.Context, func() []byte) {
	ctx, s := withAuditSlot(ctx)
	return ctx, s.read
}
