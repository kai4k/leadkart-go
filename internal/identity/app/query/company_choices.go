package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
)

// ----- CompanyChoices (ADR 0079) ----------------------------------------------

// SignInState is what a company choice is checked against now: how many sessions the person ever
// opened and the companies they are Active in, each with its login's stamp (a choice is good only
// while the offered logins' stamps, one fingerprint, and the count are still the token's,
// [jwt.CompanyChoiceClaims.Current]; ADR 0079 amendment).
type SignInState struct {
	Opened    int
	Companies []StampedCompany
}

// StampedCompany is a company a person is Active in with the security stamp of their login there
// (ADR 0079 amendment: a login is (company, email)). The stamp is never answered to a caller.
type StampedCompany struct {
	signin.Company
	Stamp string
}

// offeredFingerprint is [signin.Fingerprint] of the offered memberships as companies lists them
// now; an offered membership no longer listed (switched off, left) leaves its stamp empty, so the
// fingerprint is no longer the token's.
func offeredFingerprint(offered []string, companies []StampedCompany) string {
	proofs := make([]refreshtoken.Proof, 0, len(offered))
	for _, id := range offered {
		stamp := ""
		for _, c := range companies {
			if c.MembershipID.String() == id {
				stamp = c.Stamp
			}
		}
		proofs = append(proofs, refreshtoken.Proof{MembershipID: id, Stamp: stamp})
	}
	return signin.Fingerprint(proofs)
}

// companiesOf is the companies of cs, in order.
func companiesOf(cs []StampedCompany) []signin.Company {
	out := make([]signin.Company, len(cs))
	for i, c := range cs {
		out[i] = c.Company
	}
	return out
}

// SignInCompanyReader is the consumer-side port that reads a person's [SignInState], the
// companies ordered by the company's name (case-insensitive) then the membership id; a person who
// is gone is [person.ErrNotFound]. Cross-tenant: the adapter reads under the platform scope.
type SignInCompanyReader interface {
	SignInState(ctx context.Context, personID person.ID) (SignInState, error)
}

// CompanyChoiceVerifier verifies a company-choice token; *jwt.Issuer implements it.
type CompanyChoiceVerifier interface {
	VerifyCompanyChoice(token string) (jwt.CompanyChoiceClaims, error)
}

// ChoiceAttemptLimiter is the per-person company_choice budget the listing spends, shared with
// the choice itself: Allow spends one attempt for key and, when the budget is spent, says how long
// until the next one. httpmw.KeyedLimiter implements it.
type ChoiceAttemptLimiter interface {
	Allow(key string) (ok bool, retryAfter time.Duration)
}

// CompanyChoiceView is what a company choice still offers and until when.
type CompanyChoiceView struct {
	Companies []signin.Company
	ExpiresAt time.Time
}

// CompanyChoicesHandler lists the companies a company-choice token still offers (ADR 0079): the
// person's Active companies today that the token offered and whose members may sign in now, in
// name order, and when the token expires. The token must verify first; one attempt of the
// person's company_choice budget is spent once it does (an unverifiable token spends none and
// reads nothing). A token no longer current is refused exactly as the choice refuses it
// ([signin.ErrCompanyChoiceExpired]): the person's security stamp or the count of sessions they
// opened moved since it was issued (a credential change, or a sign-in, the token's own choice
// included), or the
// person is gone; the BFF never shows a picker the choice would then refuse.
type CompanyChoicesHandler struct {
	verifier CompanyChoiceVerifier
	reader   SignInCompanyReader
	attempts ChoiceAttemptLimiter
}

// NewCompanyChoicesHandler wires the handler; every dependency is required.
func NewCompanyChoicesHandler(verifier CompanyChoiceVerifier, reader SignInCompanyReader, attempts ChoiceAttemptLimiter) CompanyChoicesHandler {
	if verifier == nil || reader == nil || attempts == nil {
		panic("query: NewCompanyChoicesHandler verifier, reader and attempt budget required")
	}
	return CompanyChoicesHandler{verifier: verifier, reader: reader, attempts: attempts}
}

// Handle answers the companies token still offers. See [CompanyChoicesHandler].
func (h CompanyChoicesHandler) Handle(ctx context.Context, token string) (CompanyChoiceView, error) {
	claims, err := h.verifier.VerifyCompanyChoice(token)
	if err != nil {
		return CompanyChoiceView{}, signin.ErrCompanyChoiceExpired
	}
	if ok, wait := h.attempts.Allow(claims.Subject); !ok {
		return CompanyChoiceView{}, &signin.TooManyAttemptsError{RetryAfter: wait}
	}
	state, err := h.reader.SignInState(ctx, person.ID(claims.Subject))
	switch {
	case errors.Is(err, person.ErrNotFound):
		return CompanyChoiceView{}, signin.ErrCompanyChoiceExpired
	case err != nil:
		return CompanyChoiceView{}, fmt.Errorf("company choices: %w", err)
	case !claims.Current(offeredFingerprint(claims.Offered, state.Companies), state.Opened):
		// the choice's own check (review T4-6 M2): never a picker the choice would then refuse
		return CompanyChoiceView{}, signin.ErrCompanyChoiceExpired
	}
	out := make([]signin.Company, 0, len(state.Companies))
	for _, c := range signin.Open(companiesOf(state.Companies)) {
		if slices.Contains(claims.Offered, c.MembershipID.String()) {
			out = append(out, c)
		}
	}
	return CompanyChoiceView{Companies: out, ExpiresAt: claims.ExpiresAt.UTC()}, nil
}
