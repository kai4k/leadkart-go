package messaging

import (
	"context"
	"encoding/json"
	"sync"
)

// auditSlotKey is the context key of a message's audit slot.
type auditSlotKey struct{}

// auditSlot holds what the handler of one message told the audit row. The handler may run on another
// goroutine than the middleware (the attempt timeout), so it is guarded.
type auditSlot struct {
	mu      sync.Mutex
	payload []byte
}

// withAuditSlot returns ctx carrying a fresh slot, and the slot.
func withAuditSlot(ctx context.Context) (context.Context, *auditSlot) {
	s := &auditSlot{}
	return context.WithValue(ctx, auditSlotKey{}, s), s
}

func (s *auditSlot) read() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.payload
}

// AnnotateAudit tells the audit row of the message being handled what the handler did: the row's payload
// becomes {"handler": handler, "details": details}, so a subscriber's row names the handler (two modules
// consume one message and write one row each) and what it changed (the ids). A later call replaces an
// earlier one (a retried attempt). details must marshal to JSON; one that does not is left out, and a
// context outside AuditMiddleware ignores the call: the audit row never fails the handler.
func AnnotateAudit(ctx context.Context, handler string, details any) {
	s, ok := ctx.Value(auditSlotKey{}).(*auditSlot)
	if !ok {
		return
	}
	b, err := json.Marshal(struct {
		Handler string `json:"handler"`
		Details any    `json:"details,omitzero"`
	}{Handler: handler, Details: details})
	if err != nil {
		return
	}
	s.mu.Lock()
	s.payload = b
	s.mu.Unlock()
}

// CaptureAudit returns ctx with an audit slot and a func that reads what the handler annotated: the way a
// handler's unit test sees what its audit row would carry, without the router.
func CaptureAudit(ctx context.Context) (context.Context, func() []byte) {
	ctx, s := withAuditSlot(ctx)
	return ctx, s.read
}
