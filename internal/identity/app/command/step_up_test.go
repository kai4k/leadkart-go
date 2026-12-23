package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// Staff two-step sign-in, signed in (production lane Task 15): the command layer over fakes. The
// wire, the lockout counts and the gates are proven end to end in cmd/api (mfa_step_up_integration_test.go).

// signedInWithFactor signs a new person in with the code of their factor (at testNow) and answers the session,
// its access token's claims and the factor's secret.
func signedInWithFactor(t *testing.T, rig mfaRig) (command.SignedInSession, *jwt.Claims, string) {
	t.Helper()
	return signedInAt(t, rig, "acme")
}

// signedInAt is signedInWithFactor in the company slug names (tenancy.PlatformSlug: a staff member).
func signedInAt(t *testing.T, rig mfaRig, slug string) (command.SignedInSession, *jwt.Claims, string) {
	t.Helper()
	const plain = "correct horse battery staple"
	p := newUUIDPerson(t)
	tn := newTenantWithSlug(t, slug)
	if slug == tenancy.PlatformSlug {
		rig.router.slugs = map[tenancy.ID]string{tn.ID(): tenancy.PlatformSlug}
	}
	seedLoginCandidate(t, rig.wiredLoginRig, p, activeMembership(t, p, tn), plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	secret := seedConfirmedFactor(t, rig.factors, p.ID().String())
	_, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "unit"})
	var required *command.MfaRequiredError
	if !errors.As(err, &required) {
		t.Fatalf("Handle: %v, want mfa_required", err)
	}
	res, err := rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: required.Challenge.Token, Code: codeAt(t, secret, testNow)})
	if err != nil {
		t.Fatalf("mfa login: %v", err)
	}
	c, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	return command.SignedInSession{
		PersonID: p.ID(), LoginID: memberid.ID(c.MembershipID), FamilyID: refreshtoken.FamilyID(c.FamilyID), Platform: c.IsPlatform,
	}, c, secret
}

func TestStepUpHandler_ACodeStepsUpTheSessionAndAWrongOneCounts(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, false)
	s, claims, secret := signedInWithFactor(t, rig)
	_, err := rig.handler.NewStepUp().Handle(t.Context(), command.StepUpCommand{Session: s, Claims: *claims, Code: "000000"})
	var invalid *command.MfaCodeInvalidError
	if !errors.As(err, &invalid) || invalid.AttemptsLeft != 9 {
		t.Fatalf("a wrong code: %v, want mfa_code_invalid with 9 attempts left", err)
	}
	// The sign-in spent the step at testNow; the next step is inside the skew and not used yet.
	out, err := rig.handler.NewStepUp().Handle(t.Context(), command.StepUpCommand{Session: s, Claims: *claims, Code: codeAt(t, secret, testNow.Add(30*time.Second))})
	if err != nil {
		t.Fatalf("the right code: %v", err)
	}
	got, err := rig.issuer.Verify(out.AccessToken)
	if err != nil || !got.StepUpTime().Equal(testNow) || !out.ExpiresAt.Equal(claims.ExpiresAt.Time) {
		t.Fatalf("token %+v (%v), want step_up_at at the code's time and the presented expiry", got, err)
	}
	fam, err := rig.families.GetByID(t.Context(), s.FamilyID)
	if err != nil || !fam.StepUpAt().Equal(testNow) {
		t.Fatalf("family step_up_at %v (%v), want the code's time", fam.StepUpAt(), err)
	}
}

func TestMeMfaEnrolmentHandler_ReplacingAFactorNeedsAFreshStepUp(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, false)
	s, _, _ := signedInAt(t, rig, tenancy.PlatformSlug)
	if _, err := rig.handler.NewMeMfaEnrolment().Handle(t.Context(), s); !errors.Is(err, command.ErrStepUpRequired) {
		t.Fatalf("no step-up: %v, want ErrStepUpRequired", err)
	}
	if _, err := rig.handler.NewMfaRecoveryCodes().Handle(t.Context(), s); !errors.Is(err, command.ErrStepUpRequired) {
		t.Fatalf("recovery codes with no step-up: %v, want ErrStepUpRequired", err)
	}
	s.StepUpAt = testNow // stepped up with the factor it holds
	codes, err := rig.handler.NewMfaRecoveryCodes().Handle(t.Context(), s)
	if err != nil || len(codes) != mfa.RecoveryCodeCount {
		t.Fatalf("recovery codes after a step-up: %d codes, %v", len(codes), err)
	}
	got, err := rig.handler.NewMeMfaEnrolment().Handle(t.Context(), s)
	if err != nil || got.Secret == "" {
		t.Fatalf("a fresh step-up: %v %+v, want a new secret", err, got)
	}
	_, err = rig.handler.NewMeMfaEnrolmentConfirm().Handle(t.Context(), command.MeMfaEnrolmentConfirmCommand{Session: s, Code: "000000"})
	var invalid *command.MfaCodeInvalidError
	if !errors.As(err, &invalid) {
		t.Fatalf("a wrong first code: %v, want mfa_code_invalid", err)
	}
	codes, err = rig.handler.NewMeMfaEnrolmentConfirm().Handle(t.Context(), command.MeMfaEnrolmentConfirmCommand{Session: s, Code: codeAt(t, got.Secret, testNow)})
	if err != nil || len(codes) != mfa.RecoveryCodeCount {
		t.Fatalf("the first code: %d codes, %v", len(codes), err)
	}
}

func TestMfaStatusHandler_ReportsTheConfirmedFactor(t *testing.T) {
	t.Parallel()
	factors := mfatest.NewFakeRepository()
	p := newUUIDPerson(t)
	h := query.NewMfaStatusHandler(factors, true)
	v, err := h.Handle(t.Context(), query.MfaStatusQuery{PersonID: p.ID(), Platform: true})
	if err != nil || !v.Required || v.Enrolled {
		t.Fatalf("no factor: %+v %v, want required and not enrolled", v, err)
	}
	seedConfirmedFactor(t, factors, p.ID().String())
	v, err = h.Handle(t.Context(), query.MfaStatusQuery{PersonID: p.ID()})
	if err != nil || v.Required || !v.Enrolled || v.ConfirmedAt.IsZero() {
		t.Fatalf("a factor, a company session: %+v %v, want enrolled and not required", v, err)
	}
}

func TestMfaResetHandler_RefusesWithoutAReasonOrAuthority(t *testing.T) {
	t.Parallel()
	rig := newMfaRig(t, false)
	h := command.NewMfaResetHandler(command.PersonChangeGuard{}, rig.memberships, rig.logins, rig.families, rig.factors, rig.codes, rig.events, func() time.Time { return testNow }, testNewStamp)
	p := newUUIDPerson(t)
	if err := h.Handle(t.Context(), command.MfaResetCommand{PersonID: p.ID(), Reason: "short"}); !errors.Is(err, command.ErrMfaResetReason) {
		t.Fatalf("a 5-character reason: %v, want ErrMfaResetReason", err)
	}
	if err := h.Handle(t.Context(), command.MfaResetCommand{PersonID: p.ID(), Reason: "lost phone, ticket 4412"}); !errors.Is(err, authority.ErrNoAuthority) {
		t.Fatalf("no actor: %v, want ErrNoAuthority", err)
	}
}
