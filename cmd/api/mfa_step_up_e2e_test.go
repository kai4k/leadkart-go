//go:build integration

// arch-test:no-timeout-needed — every call runs on t.Context() through the e2e fixture's HTTP
// client, which carries its own timeout, like the other e2e files.

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Staff two-step sign-in, signed in (production lane Task 15): step-up, the impersonation and scope
// gates, self-service, the staff reset and its replay, over the real chain.

const scopeReason = "support ticket 4412"

// enrolledStaff enrols a platform member at sign-in (required mode) and answers the session and the
// factor's secret.
func (f e2eFixture) enrolledStaff(t *testing.T) (staffMember, ports.LoginResponse, string) {
	t.Helper()
	staff := f.registerStaff(t, false)
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	secret := f.enrol(t, token).Secret
	out := f.confirmEnrolment(t, token, secret)
	if out.Session == nil {
		t.Fatalf("enrolment answered no session: %+v", out)
	}
	return staff, *out.Session, secret
}

// stepUp steps up with the authenticator's next code (the sign-in spent the current one) and
// answers the new access token.
func (f e2eFixture) stepUp(t *testing.T, access, secret string) string {
	t.Helper()
	r := f.authedJSON(t, http.MethodPost, "/api/v1/auth/step-up", access,
		ports.MfaCodeOnlyRequest{Code: totpAt(t, secret, time.Now().Add(30*time.Second))})
	f.wantStatus(t, "step-up", r, http.StatusOK)
	out := decodeInto[ports.StepUpResponse](t, r.body)
	if out.AccessToken == "" || out.TokenType != "Bearer" {
		t.Fatalf("step-up answer %+v", out)
	}
	return out.AccessToken
}

func (f e2eFixture) startImpersonation(t *testing.T, access, tenantID string) httpResp {
	t.Helper()
	return f.authedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", access,
		ports.CreateImpersonationSessionRequest{TargetTenantID: tenantID, Reason: scopeReason, DurationMinutes: 30})
}

func (f e2eFixture) scopedUsers(t *testing.T, access, tenantID string) httpResp {
	t.Helper()
	return f.doWithHeaders(t, http.MethodGet, "/api/v1/users", access, nil,
		map[string]string{"X-Tenant-Id": tenantID, "X-Tenant-Scope-Reason": scopeReason})
}

func TestE2E_Impersonation_NeedsAFreshStepUp(t *testing.T) {
	t.Parallel()
	f, w := mfaFixture(t, config.StaffMfaRequired)
	// An operator holding the impersonation and scope permissions, with a confirmed factor.
	opID, opTok := scopeOperator(t, f)
	secret := seedFactor(t, w, opID)
	session := ports.LoginResponse{AccessToken: opTok}
	alpha := f.registerAndLogin(t, "alpha")

	r := f.startImpersonation(t, session.AccessToken, alpha.TenantID)
	if r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("impersonation without a step-up: %d %s, want 403 step_up_required", r.status, r.body)
	}
	if r := f.scopedUsers(t, session.AccessToken, alpha.TenantID); r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("a scoped read without a step-up: %d %s, want 403 step_up_required", r.status, r.body)
	}
	stepped := f.stepUp(t, session.AccessToken, secret)
	if _, ok := tokenClaims(t, stepped)["step_up_at"].(float64); !ok {
		t.Fatalf("the stepped-up token has no step_up_at: %v", tokenClaims(t, stepped))
	}
	f.wantStatus(t, "a scoped read after the step-up", f.scopedUsers(t, stepped, alpha.TenantID), http.StatusOK)
	f.wantStatus(t, "impersonation after the step-up", f.startImpersonation(t, stepped, alpha.TenantID), http.StatusCreated)
}

func TestE2E_Impersonation_OptionalUnenrolledPasses(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaOptional)
	_, access := scopeOperator(t, f)
	if _, ok := tokenClaims(t, access)["amr"]; ok {
		t.Fatal("the operator's token carries amr: it must hold no second factor for this case")
	}
	alpha := f.registerAndLogin(t, "alpha")
	f.wantStatus(t, "a scoped read", f.scopedUsers(t, access, alpha.TenantID), http.StatusOK)
	f.wantStatus(t, "impersonation", f.startImpersonation(t, access, alpha.TenantID), http.StatusCreated)
}

// Round 2 item 3: in optional mode an operator who holds a live factor but whose token lacks it (a
// session signed in before the factor; amr without otp) is not stepped up: the scope gate reads the
// factor from the session guard, not only the token's amr, and asks for the step-up.
func TestE2E_ScopeGate_OptionalHolderWhoseTokenLacksTheFactorMustStepUp(t *testing.T) {
	t.Parallel()
	f, w := mfaFixture(t, config.StaffMfaOptional)
	opID, access := scopeOperator(t, f)
	if _, ok := tokenClaims(t, access)["amr"]; ok {
		t.Fatal("the operator's token carries amr: it must not say otp for this case")
	}
	secret := seedFactor(t, w, opID)
	alpha := f.registerAndLogin(t, "alpha")

	r := f.scopedUsers(t, access, alpha.TenantID)
	if r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("a holder's scoped read with a token without otp: %d %s, want 403 step_up_required", r.status, r.body)
	}
	stepped := f.stepUp(t, access, secret)
	f.wantStatus(t, "a scoped read after the step-up", f.scopedUsers(t, stepped, alpha.TenantID), http.StatusOK)
}

func TestE2E_Impersonation_RequiredUnenrolledRefused(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	p := permission.IdentityPermissions
	// A token of an operator with no factor: login forces enrolment first, so this is the backstop.
	op := mintOperatorJWTExact(t, f, "", []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	alpha := f.registerAndLogin(t, "alpha")
	r := f.startImpersonation(t, op, alpha.TenantID)
	if r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("an unenrolled operator in required: %d %s, want 403 step_up_required", r.status, r.body)
	}
}

func TestE2E_StepUp_WrongCodeIs403AndCountsOnce(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	_, session, _ := f.enrolledStaff(t)
	for _, want := range []int{9, 8} {
		r := f.authedJSON(t, http.MethodPost, "/api/v1/auth/step-up", session.AccessToken, ports.MfaCodeOnlyRequest{Code: "000000"})
		if r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
			t.Fatalf("a wrong code: %d %s, want 403 mfa_code_invalid", r.status, r.body)
		}
		if h := r.header.Get("WWW-Authenticate"); h != "" {
			t.Fatalf("a wrong code carries WWW-Authenticate %q: the BFF would refresh and replay it", h)
		}
		if left := decodeInto[ports.MfaCodeInvalidProblem](t, r.body).AttemptsLeft; left != want {
			t.Fatalf("attempts_left %d, want %d (each wrong code counts once)", left, want)
		}
	}
}

func TestE2E_StepUp_WrongCodeCountsTowardLockout(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff, session, _ := f.enrolledStaff(t)
	var last httpResp
	for range 10 {
		last = f.authedJSON(t, http.MethodPost, "/api/v1/auth/step-up", session.AccessToken, ports.MfaCodeOnlyRequest{Code: "000000"})
	}
	if last.status != http.StatusLocked {
		t.Fatalf("the tenth wrong code: %d %s, want 423", last.status, last.body)
	}
	if r := f.loginRaw(t, staff.email, staff.password); r.status != http.StatusLocked {
		t.Fatalf("the password after the lock: %d %s, want 423", r.status, r.body)
	}
}

// Round 4: five wrong codes stand, then twenty come at once, half stepping up and half signing in. They share
// one count: only the five guesses left are checked, the codes lock once and the person is told once. The lock
// refuses a right code too, and LeadKart staff resetting the factor takes the count and the lock away.
func TestE2E_MfaCodes_ParallelWrongCodesSetOneLockAndOneNotice(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff, session, secret := f.enrolledStaff(t)
	challenges := [2]string{}
	for i := range challenges {
		challenges[i] = f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	}
	counts := adapters.NewMfaCodeCountsPG(f.Pool, pg.NewTransactor(f.Pool))
	for range mfa.CodesPerLock / 2 {
		if _, err := counts.Register(t.Context(), staff.personID, mfa.StandardCodeLockPolicy(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	var (
		wg    sync.WaitGroup
		start = make(chan struct{})
		got   [20]httpResp
	)
	for i := range got {
		wg.Go(func() {
			<-start
			if i%2 == 0 {
				got[i] = f.authedJSON(t, http.MethodPost, "/api/v1/auth/step-up", session.AccessToken, ports.MfaCodeOnlyRequest{Code: "000000"})
				return
			}
			got[i] = f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: challenges[i/2%2], Code: "000000"})
		})
	}
	close(start)
	wg.Wait()
	wrong := 0
	for _, r := range got {
		switch {
		case errCodeOf(r) == ports.ErrCodeMfaCodeInvalid:
			wrong++
		case r.status != http.StatusLocked:
			t.Fatalf("a parallel wrong code: %d %s, want mfa_code_invalid or 423", r.status, r.body)
		}
	}
	if wrong >= mfa.CodesPerLock/2 {
		t.Fatalf("%d codes answered as wrong, want fewer than the five guesses left (the fifth locks)", wrong)
	}
	if c, err := counts.Get(t.Context(), staff.personID); err != nil || c.Failed != mfa.CodesPerLock || !c.LockedAt(time.Now()) {
		t.Fatalf("after the parallel codes: %+v (%v), want ten counted and a lock", c, err)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/auth/step-up", session.AccessToken, ports.MfaCodeOnlyRequest{Code: totpAt(t, secret, time.Now().Add(30*time.Second))}); r.status != http.StatusLocked {
		t.Fatalf("a right code during the lock: %d %s, want 423", r.status, r.body)
	}
	var told []identityevents.MfaCodeLockoutV1
	for _, e := range outboxOf[identityevents.MfaCodeLockoutV1](t, f) {
		if e.PersonID.String() == staff.personID {
			told = append(told, e)
		}
	}
	if len(told) != 1 || told[0].Streak != 1 {
		t.Fatalf("notices of the lock: %+v, want one, of streak 1", told)
	}

	_, op := resetOperator(t, f)
	f.wantStatus(t, "reset", f.authedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+staff.personID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"}), http.StatusOK)
	if c, err := counts.Get(t.Context(), staff.personID); err != nil || c != (mfa.CodeCount{}) {
		t.Fatalf("after the reset: %+v (%v), want no count and no lock", c, err)
	}
}

// outboxOf drains the outbox and answers its events of type E, in order.
func outboxOf[E identityevents.Event](t *testing.T, f e2eFixture) []E {
	t.Helper()
	var out []E
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, f.Pool) {
		var e E
		if row.Message.Metadata.Get(messaging.HeaderEventType) != e.Topic() {
			continue
		}
		if err := json.Unmarshal(row.Message.Payload, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

// Round 5, F1b and F5: five wrong codes, then a right one: the person is told of the five, once, and the count
// is over. A challenge issued before that right code counts nothing afterwards.
func TestE2E_MfaCodes_ARightCodeTellsOfFiveWrongOnes(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff, _, secret := f.enrolledStaff(t)
	earlier := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	latest := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	counts := adapters.NewMfaCodeCountsPG(f.Pool, pg.NewTransactor(f.Pool))
	for range mfa.WrongCodesTold {
		if _, err := counts.Register(t.Context(), staff.personID, mfa.StandardCodeLockPolicy(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	f.wantStatus(t, "the right code", f.postJSON(t, "/api/v1/auth/login/mfa",
		ports.MfaCodeRequest{MfaToken: latest, Code: totpAt(t, secret, time.Now().Add(30*time.Second))}), http.StatusOK)
	if r := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: earlier, Code: "000000"}); r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeMfaChallengeExpired {
		t.Fatalf("a wrong code on a challenge issued before the sign-in: %d %s, want 401 mfa_challenge_expired", r.status, r.body)
	}
	if c, err := counts.Get(t.Context(), staff.personID); err != nil || c != (mfa.CodeCount{}) {
		t.Fatalf("the count after both: %+v (%v), want none", c, err)
	}
	if told := outboxOf[identityevents.MfaWrongCodesV1](t, f); len(told) != 1 || told[0].WrongCodes != mfa.WrongCodesTold || told[0].AfterLock || told[0].PersonID.String() != staff.personID {
		t.Fatalf("told %+v, want the five, once", told)
	}
}

func TestE2E_Refresh_CarriesStepUp(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	_, session, secret := f.enrolledStaff(t)
	stepped := f.stepUp(t, session.AccessToken, secret)
	at := tokenClaims(t, stepped)["step_up_at"]
	r := f.postJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: session.RefreshToken})
	f.wantStatus(t, "refresh", r, http.StatusOK)
	claims := tokenClaims(t, decodeInto[ports.LoginResponse](t, r.body).AccessToken)
	if claims["step_up_at"] != at {
		t.Fatalf("refreshed step_up_at %v, want %v", claims["step_up_at"], at)
	}
	amr, _ := claims["amr"].([]any)
	if len(amr) != 2 || amr[1] != "otp" {
		t.Fatalf("refreshed amr %v, want [pwd otp] (the sign-in's mfa_at)", amr)
	}
}

func TestE2E_MeMfaEnrolmentConfirmation_AnswersCodesAndNoToken(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	_, session, held := f.enrolledStaff(t)
	access := f.stepUp(t, session.AccessToken, held)
	en := f.authedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment", access, nil)
	f.wantStatus(t, "self enrolment (replacing the held factor)", en, http.StatusOK)
	secret := decodeInto[ports.MfaSecretResponse](t, en.body).Secret
	c := f.authedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment/confirmation", access,
		ports.MfaCodeOnlyRequest{Code: totpAt(t, secret, time.Now())})
	f.wantStatus(t, "self confirmation", c, http.StatusOK)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(c.body, &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	if !slices.Equal(keys, []string{"recovery_codes"}) || c.header.Get("Set-Cookie") != "" {
		t.Fatalf("confirmation body keys %v, Set-Cookie %q: want exactly recovery_codes and no cookie", keys, c.header.Get("Set-Cookie"))
	}
	if codes := decodeInto[ports.RecoveryCodesResponse](t, c.body).RecoveryCodes; len(codes) != 10 {
		t.Fatalf("%d recovery codes, want 10", len(codes))
	}
	st := f.authedJSON(t, http.MethodGet, "/api/v1/auth/me/mfa", access, nil)
	f.wantStatus(t, "mfa status (this session is kept)", st, http.StatusOK)
	if v := decodeInto[ports.MeMfaResponse](t, st.body); !v.Enrolled || !v.Required || v.RecoveryCodesLeft != 10 || v.ConfirmedAt == nil {
		t.Fatalf("status %+v, want enrolled with ten codes", v)
	}
}

// Review Focus 1, the middle leg (review sec2 M-11; round 2 item 5): a staff member who lost the
// authenticator steps up from Security with a recovery code (spent: it never steps up again), replaces
// the authenticator, and from then on only the new authenticator and the new codes sign in: the old
// authenticator and the old set (revoked with the factor they belonged to) are refused.
func TestE2E_MeMfa_StepUpWithARecoveryCodeThenReplaceTheAuthenticator(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff := f.registerStaff(t, false)
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	lostSecret := f.enrol(t, token).Secret
	enrolled := f.confirmEnrolment(t, token, lostSecret)
	if enrolled.Session == nil || len(enrolled.RecoveryCodes) != 10 {
		t.Fatalf("the enrolment answered %+v, want a session and ten codes", enrolled)
	}
	oldCodes, access := enrolled.RecoveryCodes, enrolled.Session.AccessToken

	r := f.authedJSON(t, http.MethodPost, "/api/v1/auth/step-up", access, ports.MfaCodeOnlyRequest{Code: oldCodes[0]})
	f.wantStatus(t, "a step-up with a recovery code", r, http.StatusOK)
	stepped := decodeInto[ports.StepUpResponse](t, r.body).AccessToken
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/auth/step-up", stepped, ports.MfaCodeOnlyRequest{Code: oldCodes[0]}); r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
		t.Fatalf("the spent recovery code again: %d %s, want 403 mfa_code_invalid", r.status, r.body)
	}

	en := f.authedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment", stepped, nil)
	f.wantStatus(t, "replacing the authenticator after a recovery-code step-up", en, http.StatusOK)
	newSecret := decodeInto[ports.MfaSecretResponse](t, en.body).Secret
	c := f.authedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment/confirmation", stepped,
		ports.MfaCodeOnlyRequest{Code: totpAt(t, newSecret, time.Now())})
	f.wantStatus(t, "the replacement's confirmation", c, http.StatusOK)
	newCodes := decodeInto[ports.RecoveryCodesResponse](t, c.body).RecoveryCodes
	if len(newCodes) != 10 {
		t.Fatalf("%d new recovery codes, want 10", len(newCodes))
	}

	token = f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	next := time.Now().Add(30 * time.Second) // the confirmation spent the current step
	for what, code := range map[string]string{"the lost authenticator": totpAt(t, lostSecret, next), "an old recovery code": oldCodes[1]} {
		if r := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: code}); r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
			t.Fatalf("%s at sign-in: %d %s, want 401 mfa_code_invalid", what, r.status, r.body)
		}
	}
	r = f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: totpAt(t, newSecret, next)})
	f.wantStatus(t, "the new authenticator at sign-in", r, http.StatusOK)
	wantSecondFactorSession(t, decodeInto[ports.LoginResponse](t, r.body))
}

// Review sec2 I-2: self enrolment is offered only to staff replacing a factor they hold; nothing in
// optional mode enrols an unenrolled person, and a company member is never offered it.
func TestE2E_MeMfaEnrolment_NotOfferedWithoutAHeldFactor(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaOptional)
	staff := f.registerStaff(t, false)
	r := f.loginRaw(t, staff.email, staff.password)
	f.wantStatus(t, "an unenrolled staff sign-in", r, http.StatusOK)
	access := decodeInto[ports.LoginResponse](t, r.body).AccessToken
	if en := f.authedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment", access, nil); en.status != http.StatusForbidden || errCodeOf(en) != ports.ErrCodeMfaNotOffered {
		t.Fatalf("an unenrolled staff self enrolment: %d %s, want 403 mfa_not_offered", en.status, en.body)
	}
	co := f.registerAndLogin(t, "selfenrolco")
	if en := f.authedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment", co.AccessToken, nil); en.status != http.StatusForbidden || errCodeOf(en) != ports.ErrCodeMfaNotOffered {
		t.Fatalf("a company member's self enrolment: %d %s, want 403 mfa_not_offered", en.status, en.body)
	}
}

func TestE2E_RecoveryCodes_RegenerateRevokesTheOldSet(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff, session, secret := f.enrolledStaff(t)
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/recovery-codes", session.AccessToken, nil); r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("regenerate without a step-up: %d %s, want 403 step_up_required", r.status, r.body)
	}
	stepped := f.stepUp(t, session.AccessToken, secret)
	r := f.authedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/recovery-codes", stepped, nil)
	f.wantStatus(t, "regenerate", r, http.StatusOK)
	old := decodeInto[ports.RecoveryCodesResponse](t, r.body).RecoveryCodes
	r = f.authedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/recovery-codes", stepped, nil)
	f.wantStatus(t, "regenerate again", r, http.StatusOK)
	fresh := decodeInto[ports.RecoveryCodesResponse](t, r.body).RecoveryCodes

	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	if r := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: old[0]}); r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
		t.Fatalf("a code of the replaced set: %d %s, want 401 mfa_code_invalid", r.status, r.body)
	}
	f.wantStatus(t, "a code of the new set", f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: fresh[0]}), http.StatusOK)
}

func TestE2E_Capabilities_ReportMfa(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	_, session, secret := f.enrolledStaff(t)
	read := func(access string) ports.CapabilitiesMfaDto {
		r := f.authedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", access, nil)
		f.wantStatus(t, "capabilities", r, http.StatusOK)
		var raw struct {
			Mfa map[string]any `json:"mfa"`
		}
		if err := json.Unmarshal(r.body, &raw); err != nil {
			t.Fatalf("capabilities: %v", err)
		}
		if _, ok := raw.Mfa["step_up_at"]; !ok {
			t.Fatalf("capabilities mfa %v without step_up_at", raw.Mfa)
		}
		return decodeInto[struct {
			Mfa ports.CapabilitiesMfaDto `json:"mfa"`
		}](t, r.body).Mfa
	}
	if v := read(session.AccessToken); !v.Required || !v.Enrolled || v.StepUpAt != nil {
		t.Fatalf("before a step-up: %+v, want required, enrolled, step_up_at null", v)
	}
	if v := read(f.stepUp(t, session.AccessToken, secret)); v.StepUpAt == nil || time.Since(*v.StepUpAt) > time.Minute {
		t.Fatalf("after a step-up: %+v, want step_up_at now (RFC 3339)", v)
	}
	co := f.registerAndLogin(t, "plainco")
	if v := read(co.AccessToken); v.Required || v.Enrolled || v.StepUpAt != nil {
		t.Fatalf("a company member: %+v, want false, false, null", v)
	}
}

// resetOperator is a super user holding the staff person permissions, stepped up just now (a staff
// target's factor is a super user's to reset, after a step-up in the last five minutes).
func resetOperator(t *testing.T, f e2eFixture) (string, string) {
	t.Helper()
	p := permission.IdentityPermissions
	id := ids.NewV7().String()
	return id, mintOperatorJWTSteppedUp(t, f, id, []string{p.Platform.UsersManage, p.Platform.UsersView}, true, time.Now())
}

func TestE2E_MfaReset_EndsSessionsAndForcesEnrolment(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff, session, _ := f.enrolledStaff(t)
	_, op := resetOperator(t, f)
	r := f.authedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+staff.personID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"})
	f.wantStatus(t, "reset", r, http.StatusOK)
	if got := decodeInto[ports.PersonDto](t, r.body); got.ID != staff.personID || got.MfaEnrolled {
		t.Fatalf("reset answer %+v, want the person with mfa_enrolled false", got)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", session.AccessToken, nil); r.status != http.StatusUnauthorized {
		t.Fatalf("the reset person's session: %d %s, want 401 (every session ends)", r.status, r.body)
	}
	if r := f.postJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: session.RefreshToken}); r.status != http.StatusUnauthorized {
		t.Fatalf("the reset person's refresh: %d %s, want 401", r.status, r.body)
	}
	f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+staff.personID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"}); r.status != http.StatusConflict || errCodeOf(r) != ports.ErrCodeMfaNotEnrolled {
		t.Fatalf("a second reset: %d %s, want 409 mfa_not_enrolled", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+staff.personID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "short"}); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("a short reason: %d %s, want 422", r.status, r.body)
	}
}

func TestE2E_MfaReset_RefusesOneself(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	id, op := resetOperator(t, f)
	r := f.authedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+id+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"})
	if r.status != http.StatusForbidden {
		t.Fatalf("a reset of oneself: %d %s, want 403", r.status, r.body)
	}
}

func TestE2E_MfaReset_ReplaysThroughCommandID(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff, _, _ := f.enrolledStaff(t)
	_, op := resetOperator(t, f)
	hdr := map[string]string{"X-Command-Id": ids.NewV7().String()}
	first := f.doWithHeaders(t, http.MethodPost, "/api/v1/platform/persons/"+staff.personID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"}, hdr)
	f.wantStatus(t, "reset", first, http.StatusOK)
	again := f.doWithHeaders(t, http.MethodPost, "/api/v1/platform/persons/"+staff.personID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"}, hdr)
	if again.status != http.StatusOK || again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(first.body) {
		t.Fatalf("the retry: %d %q %s, want the first answer replayed", again.status, again.header.Get("X-Idempotent-Replay"), again.body)
	}
}

// scopeOperator is an operator holding the impersonation and scope permissions, signed in (a real
// session) with no step-up; it answers the person id and the access token.
func scopeOperator(t *testing.T, f e2eFixture) (string, string) {
	t.Helper()
	p := permission.IdentityPermissions
	id := ids.NewV7().String()
	return id, mintOperatorJWTExact(t, f, id, []string{p.Platform.ImpersonationManage, p.Platform.TenantsView, p.Platform.UsersView}, false)
}
