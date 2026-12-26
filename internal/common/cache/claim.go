package cache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// claimTimeout bounds one [HybridCache.Claim], so an unreachable Redis delays the
// caller briefly and no longer.
const claimTimeout = 500 * time.Millisecond

// Claim sets key in L2 (never L1: the answer must be shared by every replica) for
// ttl unless it is already there, and reports whether this call set it. It is the
// "use this once" primitive. A caller's cancellation does not skip the write: a
// client that hangs up must not leave its one-time value unused.
func (h *HybridCache) Claim(ctx context.Context, key Key, ttl time.Duration) (bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	defer cancel()
	err := h.L2.SetArgs(ctx, key.String(), "1", redis.SetArgs{Mode: "NX", TTL: ttl}).Err()
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, redis.Nil):
		return false, nil
	default:
		return false, fmt.Errorf("cache: claim: %w", err)
	}
}
