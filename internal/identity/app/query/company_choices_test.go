package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var choiceNow = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

const choicePerson = "0190a000-0000-7000-8000-0000000000aa"

// companiesReader answers fixed companies for choicePerson, in the order given, each login with
// the stamp "stamp" and no session ever opened unless set.
type companiesReader struct {
	companies []signin.Company
	stamp     string
	opened    int
	asked     []person.ID
}

func (r *companiesReader) SignInState(_ context.Context, id person.ID) (query.SignInState, error) {
	r.asked = append(r.asked, id)
	if id != choicePerson {
		return query.SignInState{}, person.ErrNotFound
	}
	stamp := r.stamp
	if stamp == "" {
		stamp = "stamp"
	}
	out := make([]query.StampedCompany, len(r.companies))
	for i, c := range r.companies {
		out[i] = query.StampedCompany{Company: c, Stamp: stamp}
	}
	return query.SignInState{Opened: r.opened, Companies: out}, nil
}

// choiceStamp is the stamp a choice token offering ids carries when every offered login's stamp
// is "stamp" (ADR 0079 amendment: the fingerprint of the offered logins).
func choiceStamp(ids ...string) string {
	proofs := make([]refreshtoken.Proof, len(ids))
	for i, id := range ids {
		proofs[i] = refreshtoken.Proof{MembershipID: id, Stamp: "stamp"}
	}
	return signin.Fingerprint(proofs)
}

// spendRecorder records the keys spent; refuse refuses every attempt.
type spendRecorder struct {
	refuse bool
	keys   []string
}

func (s *spendRecorder) Allow(key string) (bool, time.Duration) {
	s.keys = append(s.keys, key)
	return !s.refuse, 30 * time.Second
}

func choiceIssuer(t *testing.T, now time.Time) *jwt.Issuer {
	t.Helper()
	iss, err := jwt.NewIssuer(jwt.SigningKey{KeyID: "k", Secret: []byte("0123456789abcdef0123456789abcdef")}, nil, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	return iss
}

func TestCompanyChoices_ListsTheOfferedCompaniesStillOpen(t *testing.T) {
	t.Parallel()
	iss := choiceIssuer(t, choiceNow)
	reader := &companiesReader{companies: []signin.Company{
		{MembershipID: "m-alpha", TenantID: "t-alpha", DisplayName: "alpha labs", TenantStatus: tenant.StatusActive},
		{MembershipID: "m-beta", TenantID: "t-beta", DisplayName: "Beta", TenantStatus: tenant.StatusSuspended},
		{MembershipID: "m-new", TenantID: "t-new", DisplayName: "Joined since", TenantStatus: tenant.StatusActive},
		{MembershipID: "m-zeta", TenantID: "t-zeta", DisplayName: "Zeta", TenantStatus: tenant.StatusActive},
	}}
	budget := &spendRecorder{}
	h := query.NewCompanyChoicesHandler(iss, reader, budget)
	tok, expires, err := iss.IssueCompanyChoice(jwt.CompanyChoiceArgs{PersonID: choicePerson, SecurityStamp: choiceStamp("m-alpha", "m-beta", "m-zeta"), Offered: []string{"m-alpha", "m-beta", "m-zeta"}})
	if err != nil {
		t.Fatal(err)
	}

	got, err := h.Handle(t.Context(), tok)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(got.Companies) != 2 || got.Companies[0].MembershipID != membership.ID("m-alpha") || got.Companies[1].MembershipID != membership.ID("m-zeta") {
		t.Fatalf("companies %+v, want alpha then zeta (offered and still open, in order)", got.Companies)
	}
	if got.Companies[0].DisplayName != "alpha labs" || got.Companies[0].TenantID != "t-alpha" || !got.ExpiresAt.Equal(expires) {
		t.Fatalf("first %+v expires %v, want alpha labs and %v", got.Companies[0], got.ExpiresAt, expires)
	}
	if len(budget.keys) != 1 || budget.keys[0] != choicePerson {
		t.Fatalf("budget keys %v, want one attempt of the person", budget.keys)
	}
}

func TestCompanyChoices_RefusesAnythingButAFreshChoiceToken(t *testing.T) {
	t.Parallel()
	iss := choiceIssuer(t, choiceNow)
	tok, _, err := iss.IssueCompanyChoice(jwt.CompanyChoiceArgs{PersonID: choicePerson, SecurityStamp: choiceStamp("m-alpha"), Offered: []string{"m-alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	access, err := iss.Issue(jwt.IssueArgs{PersonID: choicePerson, TenantID: "t", MembershipID: "m-alpha", SecurityStamp: "stamp", FamilyID: "f"})
	if err != nil {
		t.Fatal(err)
	}
	late := choiceIssuer(t, choiceNow.Add(6*time.Minute))
	for name, c := range map[string]struct {
		iss *jwt.Issuer
		tok string
	}{
		"expired":      {late, tok},
		"access token": {iss, access},
		"garbage":      {iss, "not-a-token"},
	} {
		reader, budget := &companiesReader{}, &spendRecorder{}
		_, err := query.NewCompanyChoicesHandler(c.iss, reader, budget).Handle(t.Context(), c.tok)
		if !errors.Is(err, signin.ErrCompanyChoiceExpired) {
			t.Errorf("%s: %v, want signin.ErrCompanyChoiceExpired", name, err)
		}
		if len(budget.keys) != 0 || len(reader.asked) != 0 {
			t.Errorf("%s: budget %v reads %v, want neither before the token verifies", name, budget.keys, reader.asked)
		}
	}
}

func TestCompanyChoices_SpentBudgetIsTooManyAttempts(t *testing.T) {
	t.Parallel()
	iss := choiceIssuer(t, choiceNow)
	tok, _, err := iss.IssueCompanyChoice(jwt.CompanyChoiceArgs{PersonID: choicePerson, SecurityStamp: choiceStamp("m-alpha"), Offered: []string{"m-alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	reader := &companiesReader{}
	_, err = query.NewCompanyChoicesHandler(iss, reader, &spendRecorder{refuse: true}).Handle(t.Context(), tok)
	var tooMany *signin.TooManyAttemptsError
	if !errors.As(err, &tooMany) || tooMany.RetryAfter != 30*time.Second || len(reader.asked) != 0 {
		t.Fatalf("spent budget: %v (reads %v), want signin.TooManyAttemptsError 30s and no read", err, reader.asked)
	}
}

// Review T4-6 M2: the listing checks the token like the choice does. A token whose stamp is no
// longer the fingerprint of the offered logins (a password change, reset or sign-out-everywhere
// of one of them since, or one switched off) or whose count of
// sessions opened moved (they signed in since, the token's own choice included) lists
// nothing: signin.ErrCompanyChoiceExpired, the choice's own answer. A person gone is the same.
func TestCompanyChoices_StaleTokenListsNothing(t *testing.T) {
	t.Parallel()
	iss := choiceIssuer(t, choiceNow)
	open := []signin.Company{{MembershipID: "m-alpha", TenantID: "t-alpha", DisplayName: "alpha", TenantStatus: tenant.StatusActive}}
	mint := func(personID string, opened int) string {
		tok, _, err := iss.IssueCompanyChoice(jwt.CompanyChoiceArgs{PersonID: personID, SecurityStamp: choiceStamp("m-alpha"), Opened: opened, Offered: []string{"m-alpha"}})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	for name, c := range map[string]struct {
		reader *companiesReader
		tok    string
	}{
		"password changed since":   {&companiesReader{companies: open, stamp: "stamp-after-change"}, mint(choicePerson, 0)},
		"offered login gone since": {&companiesReader{}, mint(choicePerson, 0)},
		"signed in since":          {&companiesReader{companies: open, opened: 2}, mint(choicePerson, 1)},
		"person gone":              {&companiesReader{companies: open}, mint("0190a000-0000-7000-8000-0000000000bb", 0)},
	} {
		got, err := query.NewCompanyChoicesHandler(iss, c.reader, &spendRecorder{}).Handle(t.Context(), c.tok)
		if !errors.Is(err, signin.ErrCompanyChoiceExpired) || len(got.Companies) != 0 {
			t.Errorf("%s: %+v %v, want nothing and signin.ErrCompanyChoiceExpired", name, got.Companies, err)
		}
	}
	// still current: listed
	got, err := query.NewCompanyChoicesHandler(iss, &companiesReader{companies: open, opened: 1}, &spendRecorder{}).Handle(t.Context(), mint(choicePerson, 1))
	if err != nil || len(got.Companies) != 1 {
		t.Fatalf("a current token: %+v %v, want alpha", got.Companies, err)
	}
}
