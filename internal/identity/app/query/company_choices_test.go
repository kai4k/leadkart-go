package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/app/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var choiceNow = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

const choicePerson = "0190a000-0000-7000-8000-0000000000aa"

// companiesReader answers fixed companies for choicePerson, in the order given.
type companiesReader struct {
	companies []signin.Company
	asked     []person.ID
}

func (r *companiesReader) SignInCompanies(_ context.Context, id person.ID) ([]signin.Company, error) {
	r.asked = append(r.asked, id)
	if id != choicePerson {
		return nil, nil
	}
	return r.companies, nil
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
	tok, expires, err := iss.IssueCompanyChoice(jwt.CompanyChoiceArgs{PersonID: choicePerson, SecurityStamp: "stamp", Offered: []string{"m-alpha", "m-beta", "m-zeta"}})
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
	tok, _, err := iss.IssueCompanyChoice(jwt.CompanyChoiceArgs{PersonID: choicePerson, SecurityStamp: "stamp", Offered: []string{"m-alpha"}})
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
	tok, _, err := iss.IssueCompanyChoice(jwt.CompanyChoiceArgs{PersonID: choicePerson, SecurityStamp: "stamp", Offered: []string{"m-alpha"}})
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
