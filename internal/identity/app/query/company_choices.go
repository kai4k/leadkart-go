package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ----- CompanyChoices (ADR 0079) ----------------------------------------------

// SignInCompany is one company a person is Active in, as the sign-in lists it: the membership,
// its company, the company's name and its status now.
type SignInCompany struct {
	MembershipID membership.ID
	TenantID     tenant.ID
	Slug         string
	DisplayName  string
	TenantStatus tenant.Status
}

// SignInCompanyReader is the consumer-side port that lists the companies a person is Active in,
// ordered by the company's name (case-insensitive) then the membership id. Cross-tenant: the
// adapter reads under the platform scope.
type SignInCompanyReader interface {
	SignInCompanies(ctx context.Context, personID person.ID) ([]SignInCompany, error)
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

// ErrCompanyChoiceExpired refuses a company-choice token that is malformed, signed by no key of
// ours, expired, or of another kind (an access token): the person signs in again.
var ErrCompanyChoiceExpired = errors.New("company choices: the choice expired; sign in again")

// TooManyAttemptsError is returned when the person's company_choice budget is spent. The HTTP
// layer answers 429 with Retry-After (rounded up to whole seconds).
type TooManyAttemptsError struct {
	RetryAfter time.Duration
}

func (e *TooManyAttemptsError) Error() string { return "company choices: too many attempts" }

// CompanyChoiceView is what a company choice still offers and until when.
type CompanyChoiceView struct {
	Companies []SignInCompany
	ExpiresAt time.Time
}

// CompanyChoicesHandler lists the companies a company-choice token still offers (ADR 0079): the
// person's Active companies today that the token offered and whose members may sign in now, in
// name order, and when the token expires. The token must verify first; one attempt of the
// person's company_choice budget is spent once it does (an unverifiable token spends none and
// reads nothing).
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
		return CompanyChoiceView{}, ErrCompanyChoiceExpired
	}
	if ok, wait := h.attempts.Allow(claims.Subject); !ok {
		return CompanyChoiceView{}, &TooManyAttemptsError{RetryAfter: wait}
	}
	all, err := h.reader.SignInCompanies(ctx, person.ID(claims.Subject))
	if err != nil {
		return CompanyChoiceView{}, fmt.Errorf("company choices: %w", err)
	}
	out := make([]SignInCompany, 0, len(all))
	for _, c := range all {
		if c.TenantStatus.MembersMaySignIn() && slices.Contains(claims.Offered, c.MembershipID.String()) {
			out = append(out, c)
		}
	}
	return CompanyChoiceView{Companies: out, ExpiresAt: claims.ExpiresAt.UTC()}, nil
}
