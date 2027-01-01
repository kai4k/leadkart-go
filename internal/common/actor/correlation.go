package actor

import "context"

type correlationKey struct{}

// WithCorrelation returns a copy of ctx carrying the correlation id of the request the work belongs to.
// It crosses the outbox with the actor, so change history links an event handler's writes to the request.
func WithCorrelation(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, correlationKey{}, id)
}

// CorrelationFromContext returns the correlation id, or "" when none is set.
func CorrelationFromContext(ctx context.Context) string {
	id, _ := ctx.Value(correlationKey{}).(string)
	return id
}
