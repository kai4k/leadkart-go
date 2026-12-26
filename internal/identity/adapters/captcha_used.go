package adapters

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/cache"
)

const (
	// maxLocalSpent caps the in-process record of spent captchas. Every entry cost its
	// sender a challenge and lives a few minutes, so the cap is far above real use.
	maxLocalSpent = 100_000

	// spentBucket groups the record by expiry: a whole group is forgotten at once, so
	// no claim walks the entries under the lock.
	spentBucket = time.Minute
)

// UsedCaptchas remembers which sign-in captchas were already used (ADR 0093):
// in Redis, so a solution works once across replicas, and in this process, so it
// still works once here while Redis is unreachable. An unreachable Redis does not
// refuse a sign-in, unless this process's record is full too: a signature that
// cannot be recorded anywhere is refused.
type UsedCaptchas struct {
	cache *cache.HybridCache
	log   *slog.Logger
	now   func() time.Time
	limit int

	mu sync.Mutex
	// spent holds the signatures by the time their group may be forgotten; challenges
	// live minutes, so there are only a handful of groups.
	spent map[time.Time]map[string]struct{}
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
	return &UsedCaptchas{cache: hc, log: log, now: now, limit: maxLocalSpent, spent: map[time.Time]map[string]struct{}{}}
}

// Claim spends signature for ttl and reports whether this was its first use.
func (u *UsedCaptchas) Claim(ctx context.Context, signature string, ttl time.Duration) bool {
	used, recorded := u.claimLocal(signature, ttl)
	if used {
		return false
	}
	first, err := u.cache.Claim(ctx, cache.PlatformKey("identity", "captcha", signature), ttl)
	if err != nil {
		u.log.WarnContext(ctx, "captcha replay check is per process: redis unavailable",
			slog.Any("error", err), slog.Bool("recorded", recorded))
		return recorded
	}
	return first
}

// claimLocal reports whether signature is already in this process's record, and
// otherwise whether it could be added.
func (u *UsedCaptchas) claimLocal(signature string, ttl time.Duration) (used, recorded bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.now()
	held := 0
	for forget, group := range u.spent {
		if !now.Before(forget) {
			delete(u.spent, forget)
			continue
		}
		if _, ok := group[signature]; ok {
			return true, false
		}
		held += len(group)
	}
	if held >= u.limit {
		return false, false
	}
	forget := now.Add(ttl).Truncate(spentBucket).Add(spentBucket)
	if u.spent[forget] == nil {
		u.spent[forget] = map[string]struct{}{}
	}
	u.spent[forget][signature] = struct{}{}
	return false, true
}
