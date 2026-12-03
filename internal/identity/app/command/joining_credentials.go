package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// revokeReasonJoinedCompany is the revocation reason of the refresh families a returning
// person's new initial password ends.
const revokeReasonJoinedCompany = "joined_company"

// joiningCredentials is the one step that attaches an EXISTING person, active in no company,
// to a company (ADR 0078, re-review RR-C1 and OOS-1): POST /users reusing the person, and a
// company registration whose owner is that person. Accounts are admin-managed: the joining
// company's admin issues the password, as for a brand-new person, so a credential last set
// under another company's authority (a password a previous admin chose at a forced change,
// an initial or temporary one that admin typed) never signs in to this company. In the
// caller's transaction: the person's credential becomes the initial password's hash, a
// must-change temporary password living the configured lifetime (any pending temporary
// password is gone with it), the stamp rotates, and every refresh family of the person ends.
// The person's InitialPasswordIssuedEvent reaches the outbox (the audit; never the value).
type joiningCredentials struct {
	families refreshtoken.Repository
	ttl      time.Duration
}

// issue replaces the credential of person id with hash, issued as issue says, at now.
// Without the families wired it refuses (fail closed: a session of the old credential would
// outlive it).
func (j joiningCredentials) issue(ctx context.Context, persons person.Repository, id person.ID, hash person.PasswordHash,
	issue person.InitialPasswordIssue, now time.Time,
) error {
	if j.families == nil {
		return errors.New("joining credentials: refresh families not wired")
	}
	expires := temporaryPasswordExpiry(j.ttl, now)
	err := persons.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
		return true, p.IssueInitialPassword(hash, issue, expires, now)
	})
	if err != nil {
		return fmt.Errorf("joining credentials: issue the initial password: %w", err)
	}
	if err := revokeFamilies(ctx, j.families, id, "", revokeReasonJoinedCompany, now); err != nil {
		return fmt.Errorf("joining credentials: %w", err)
	}
	return nil
}

// temporaryPasswordExpiry is the end of a temporary password issued at now: ttl, or
// [DefaultTemporaryPasswordTTL] when none is configured.
func temporaryPasswordExpiry(ttl time.Duration, now time.Time) time.Time {
	if ttl <= 0 {
		return now.Add(DefaultTemporaryPasswordTTL)
	}
	return now.Add(ttl)
}
