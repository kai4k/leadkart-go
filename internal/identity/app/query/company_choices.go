package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// ----- CompanyChoices (ADR 0079) ----------------------------------------------

// SignInState is what a company choice is checked against now: the person's security stamp and
// how many sessions they ever opened (a choice is good only while both are still the token's,
// [jwt.CompanyChoiceClaims.Current]) and the companies they are Active in.
type SignInState struct {
	Stamp     string
	Opened    int
	Companies []signin.Company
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
	case !claims.Current(state.Stamp, state.Opened):
		// the choice's own check (review T4-6 M2): never a picker the choice would then refuse
		return CompanyChoiceView{}, signin.ErrCompanyChoiceExpired
	}
	out := make([]signin.Company, 0, len(state.Companies))
	for _, c := range signin.Open(state.Companies) {
		if slices.Contains(claims.Offered, c.MembershipID.String()) {
			out = append(out, c)
		}
	}
	return CompanyChoiceView{Companies: out, ExpiresAt: claims.ExpiresAt.UTC()}, nil
}
