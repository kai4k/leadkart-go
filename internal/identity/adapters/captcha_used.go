package adapters

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/cache"
)

// maxLocalSpent caps the in-process record of spent captchas. Every entry cost its
// sender a proof of work and lives a few minutes, so the cap is far above real use.
const maxLocalSpent = 100_000

// UsedCaptchas remembers which sign-in captchas were already used (ADR 0093):
// in Redis, so a solution works once across replicas, and in this process, so it
// still works once here while Redis is unreachable. An unreachable Redis never
// refuses a sign-in, as the in-memory sign-in limits never do.
type UsedCaptchas struct {
	cache *cache.HybridCache
	log   *slog.Logger
	now   func() time.Time

	mu    sync.Mutex
	spent map[string]time.Time // signature -> when it may be forgotten
}

// NewUsedCaptchas wires the store over the host's cache.
func NewUsedCaptchas(hc *cache.HybridCache, log *slog.Logger, now func() time.Time) *UsedCaptchas {
	if hc == nil {
		panic("adapters: NewUsedCaptchas cache required")
	}
	if now == nil {
		panic("adapters: NewUsedCaptchas now required")
	}
	if log == nil {
		panic("adapters: NewUsedCaptchas log required")
	}
	return &UsedCaptchas{cache: hc, log: log, now: now, spent: map[string]time.Time{}}
}

// Claim spends signature for ttl and reports whether this was its first use.
func (u *UsedCaptchas) Claim(ctx context.Context, signature string, ttl time.Duration) bool {
	if !u.claimLocal(signature, ttl) {
		return false
	}
	first, err := u.cache.Claim(ctx, "identity:captcha:"+signature, ttl)
	if err != nil {
		u.log.WarnContext(ctx, "captcha replay check is per process: redis unavailable", slog.Any("error", err))
		return true
	}
	return first
}

func (u *UsedCaptchas) claimLocal(signature string, ttl time.Duration) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.now()
	if until, ok := u.spent[signature]; ok && now.Before(until) {
		return false
	}
	if len(u.spent) >= maxLocalSpent {
		for s, until := range u.spent {
			if !now.Before(until) {
				delete(u.spent, s)
			}
		}
	}
	if len(u.spent) < maxLocalSpent {
		u.spent[signature] = now.Add(ttl)
	}
	return true
}
