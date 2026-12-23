package adapters

import (
	"context"
	"log/slog"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// GuardEvictionHook is the [mfa.LivenessHook] that drops the person's cached session guard once the
// transaction of the factor write commits (round 3, M-F): the guard carries "holds a second factor", which
// the write just changed. Best-effort like every eviction (the cache TTL bounds a failure); outside a
// transaction it runs at once.
func GuardEvictionHook(guards person.StampEvictor) mfa.LivenessHook {
	if guards == nil {
		panic("adapters: GuardEvictionHook needs the guard cache")
	}
	return func(ctx context.Context, personID string) {
		pg.OnCommit(ctx, func(ctx context.Context) {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if err := guards.Invalidate(ctx, person.ID(personID)); err != nil {
				slog.ErrorContext(ctx, "session guard not evicted after a second-factor change", "err", err)
			}
		})
	}
}
