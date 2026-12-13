package messaging

import "time"

// SagaStalled reports whether a saga record that is still pending has waited for its confirmation for
// [SagaStallAfter] since it was (re)requested. Derived from the clock on every read, never stored (design X4E §6).
// The one place the rule lives: the purchase read models call it, and the composition root hands it to
// Dispatch as a consignmentnote.StallRule (the domain imports no messaging), so every saga record stalls alike.
func SagaStalled(pending bool, requestedAt, now time.Time) bool {
	return pending && now.Sub(requestedAt) >= SagaStallAfter
}
