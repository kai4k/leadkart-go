package bulkimporthttp

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Limiter is a keyed token bucket (httpmw.KeyedLimiter): Allow spends one token of key's
// bucket, or reports how long until one is free.
type Limiter interface {
	Allow(key string) (ok bool, retryAfter time.Duration)
}

// keyPrefix names the bulk import bucket of a company; every kind spends from the same one.
const keyPrefix = "bulk-import:"

// RateLimitedError is a chunk refused because the company's bulk budget is spent.
type RateLimitedError struct {
	// RetryAfter is how long until the budget has a token again.
	RetryAfter time.Duration
}

func (e *RateLimitedError) Error() string {
	return "bulk import: the company's budget is spent, retry after " + e.RetryAfter.String()
}

// Spend takes one chunk from the company's bulk import budget (dry runs and commits of
// every kind alike), or returns a [*RateLimitedError].
func Spend(l Limiter, tenantID tenancy.ID) error {
	if ok, wait := l.Allow(keyPrefix + tenantID.String()); !ok {
		return &RateLimitedError{RetryAfter: wait}
	}
	return nil
}
