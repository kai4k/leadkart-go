package bulkimporthttp

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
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

// Start is what [Begin] checks of one chunk of a per-row kind.
type Start struct {
	Tenant    tenancy.ID
	Actor     bulkimport.Actor
	ImportID  uuid.UUID
	DryRun    bool
	Retry     bool
	CommandID uuid.UUID
}

// Begin is what every per-row kind checks of a chunk before anything is read, in order: exactly one
// author (completeness.ErrAuthor), then a retry from the Import inbox names its import
// ([bulkimport.ErrRetryWithoutImport]) and spends nothing (it runs inside the inbox's command), a commit carries
// its command id ([bulkimport.ErrCommandIDRequired]), and a dry run or a commit spends one chunk of the company's
// budget ([Spend]).
func Begin(budget Limiter, s Start) error {
	m := ""
	if s.Actor.MembershipID != uuid.Nil {
		m = s.Actor.MembershipID.String()
	}
	if err := completeness.CheckAuthor(m, s.Actor.OperatorPersonID); err != nil {
		return err
	}
	switch {
	case s.Retry && s.ImportID == uuid.Nil:
		return bulkimport.ErrRetryWithoutImport
	case s.Retry:
		return nil
	case !s.DryRun && s.CommandID == uuid.Nil:
		return bulkimport.ErrCommandIDRequired
	}
	return Spend(budget, s.Tenant)
}
