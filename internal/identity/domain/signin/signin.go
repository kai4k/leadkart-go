// Package signin is what the command side (login, the company choice, every credential flow's
// attempt budget) and the query side (the company-choice listing) of identity share: the
// companies a person may sign in to, the refusal of a company choice no longer good, and the
// refusal of a spent attempt budget (ADR 0079). The query package may not import the command
// package, so one definition lives here, below both.
package signin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Company is one company a person is Active in, as the sign-in sees it: the membership, its
// company, the company's name and its status now (only a company whose members may sign in is
// offered, [tenant.Status.MembersMaySignIn]).
type Company struct {
	MembershipID memberid.ID
	TenantID     tenancy.ID
	Slug         string
	DisplayName  string
	TenantStatus tenant.Status
}

// Candidate is one CURRENT (Active or Inactive) membership of a person as the sign-in sees it,
// with its login (ADR 0079 amendment, 2026-12-09: a login is a membership's): the password is
// checked against every candidate that has one. Hash is zero when the membership has no login
// or no password yet (an imported member awaiting activation).
type Candidate struct {
	Company                    Company
	Active                     bool
	Hash                       person.PasswordHash
	Stamp                      string
	MustChangePassword         bool
	TemporaryPasswordExpiresAt time.Time
	// PasswordSetAt is when the login's password was set ([login.PasswordSettled]).
	PasswordSetAt time.Time
}

// TemporaryPasswordExpired reports whether the candidate's password is an admin-issued temporary
// one whose lifetime is over at now.
func (c Candidate) TemporaryPasswordExpired(now time.Time) bool {
	return !c.TemporaryPasswordExpiresAt.IsZero() && !now.Before(c.TemporaryPasswordExpiresAt)
}

// Proof is the proof a sign-in leaves on its session: the membership whose password it proved
// and its login's stamp then.
func (c Candidate) Proof() refreshtoken.Proof {
	return refreshtoken.Proof{MembershipID: c.Company.MembershipID.String(), Stamp: c.Stamp}
}

// Fingerprint is one string for a set of proofs, whatever their order: the SHA-256 of the sorted
// "membership:stamp" pairs. A company-choice token carries it as its stamp, so the choice (and
// its listing) is refused once the login of any offered company changed since the password was
// proved (ADR 0079 amendment).
func Fingerprint(proofs []refreshtoken.Proof) string {
	pairs := make([]string, len(proofs))
	for i, p := range proofs {
		pairs[i] = p.MembershipID + ":" + p.Stamp
	}
	slices.Sort(pairs)
	sum := sha256.Sum256([]byte(strings.Join(pairs, ",")))
	return hex.EncodeToString(sum[:])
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
