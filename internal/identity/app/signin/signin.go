// Package signin is what the command side (login, the company choice, every credential flow's
// attempt budget) and the query side (the company-choice listing) of identity share: the
// companies a person may sign in to, the refusal of a company choice no longer good, and the
// refusal of a spent attempt budget (ADR 0079). The query package may not import the command
// package, so one definition lives here, below both.
package signin

import (
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Company is one company a person is Active in, as the sign-in sees it: the membership, its
// company, the company's name and its status now (only a company whose members may sign in is
// offered, [tenant.Status.MembersMaySignIn]).
type Company struct {
	MembershipID membership.ID
	TenantID     tenant.ID
	Slug         string
	DisplayName  string
	TenantStatus tenant.Status
}

// Open keeps the companies whose members may sign in now, in their order.
func Open(companies []Company) []Company {
	var out []Company
	for _, c := range companies {
		if c.TenantStatus.MembersMaySignIn() {
			out = append(out, c)
		}
	}
	return out
}

// ErrCompanyChoiceExpired refuses a company choice whose token is malformed, signed by no key of
// ours, expired, of another kind (an access token), or no longer current: the person's credential
// changed since the password was proved (their security stamp rotated), a session of the person
// opened since, whatever sign-out followed (the choice's own, another sign-in, a company switch: a
// choice is used once), or the person or the membership is gone.
// The person signs in again.
var ErrCompanyChoiceExpired = errors.New("company choice: the choice expired; sign in again")

// TooManyAttemptsError is returned when a per-person (or per-session) attempt budget is spent:
// change-password, refresh, the company choice and its listing, and per acting person an admin's
// password reset or email change, and an email-change request (ADR 0078, 0079). The HTTP layer
// answers 429 with Retry-After (rounded up to whole seconds).
type TooManyAttemptsError struct {
	RetryAfter time.Duration
}

func (e *TooManyAttemptsError) Error() string { return "too many attempts" }
