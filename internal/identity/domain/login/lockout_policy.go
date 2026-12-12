package login

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// LockoutPolicy is the failed-attempt policy of a login: MaxFailures failures within Window lock
// the login for LockFor (NIST 800-63B §5.2.2). The domain builds it ([StandardLockoutPolicy]) and
// hands it to the repository's atomic statements, which take no thresholds of their own, so the
// aggregate ([Login.RegisterFailedLoginUnder]) and the SQL cannot drift apart (ADR 0068 D12).
type LockoutPolicy struct {
	MaxFailures int
	Window      time.Duration
	LockFor     time.Duration
}

// StandardLockoutPolicy is the policy every login and the phantom counter of an address with no
// usable account run under: [person.MaxFailedLogins], [person.LockoutWindow], [person.LockoutDuration].
func StandardLockoutPolicy() LockoutPolicy {
	return LockoutPolicy{MaxFailures: person.MaxFailedLogins, Window: person.LockoutWindow, LockFor: person.LockoutDuration}
}
