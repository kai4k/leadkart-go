//go:build integration

// arch-test:no-timeout-needed — every call runs on t.Context() through the http fixture's HTTP
// client, which carries its own timeout, like the other http files.

package ports_test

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
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Staff two-step sign-in, signed in (production lane Task 15): step-up, the impersonation and scope
// gates, self-service, the staff reset and its replay, over the real chain.

func TestHTTP_Impersonation_NeedsAFreshStepUp(t *testing.T) {
	t.Parallel()
	f, w := hosttest.MfaFixture(t, config.StaffMfaRequired)
	// An operator holding the impersonation and scope permissions, with a confirmed factor.
	opID, opTok := scopeOperator(t, f)
	secret := hosttest.SeedFactor(t, w, opID)
	session := ports.LoginResponse{AccessToken: opTok}
	alpha := f.RegisterAndLogin(t, "alpha")

	r := f.StartImpersonation(t, session.AccessToken, alpha.TenantID)
	if r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("impersonation without a step-up: %d %s, want 403 step_up_required", r.Status, r.Body)
	}
	if r := f.ScopedUsers(t, session.AccessToken, alpha.TenantID); r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("a scoped read without a step-up: %d %s, want 403 step_up_required", r.Status, r.Body)
	}
	stepped := f.StepUp(t, session.AccessToken, secret)
	if _, ok := hosttest.TokenClaims(t, stepped)["step_up_at"].(float64); !ok {
		t.Fatalf("the stepped-up token has no step_up_at: %v", hosttest.TokenClaims(t, stepped))
	}
	f.WantStatus(t, "a scoped read after the step-up", f.ScopedUsers(t, stepped, alpha.TenantID), http.StatusOK)
	f.WantStatus(t, "impersonation after the step-up", f.StartImpersonation(t, stepped, alpha.TenantID), http.StatusCreated)
}

func TestHTTP_Impersonation_OptionalUnenrolledPasses(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaOptional)
	_, access := scopeOperator(t, f)
	if _, ok := hosttest.TokenClaims(t, access)["amr"]; ok {
		t.Fatal("the operator's token carries amr: it must hold no second factor for this case")
	}
	alpha := f.RegisterAndLogin(t, "alpha")
	f.WantStatus(t, "a scoped read", f.ScopedUsers(t, access, alpha.TenantID), http.StatusOK)
	f.WantStatus(t, "impersonation", f.StartImpersonation(t, access, alpha.TenantID), http.StatusCreated)
}

// Round 2 item 3: in optional mode an operator who holds a live factor but whose token lacks it (a
// session signed in before the factor; amr without otp) is not stepped up: the scope gate reads the
// factor from the session guard, not only the token's amr, and asks for the step-up.
func TestHTTP_ScopeGate_OptionalHolderWhoseTokenLacksTheFactorMustStepUp(t *testing.T) {
	t.Parallel()
	f, w := hosttest.MfaFixture(t, config.StaffMfaOptional)
	opID, access := scopeOperator(t, f)
	if _, ok := hosttest.TokenClaims(t, access)["amr"]; ok {
		t.Fatal("the operator's token carries amr: it must not say otp for this case")
	}
	secret := hosttest.SeedFactor(t, w, opID)
	alpha := f.RegisterAndLogin(t, "alpha")

	r := f.ScopedUsers(t, access, alpha.TenantID)
	if r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("a holder's scoped read with a token without otp: %d %s, want 403 step_up_required", r.Status, r.Body)
	}
	stepped := f.StepUp(t, access, secret)
	f.WantStatus(t, "a scoped read after the step-up", f.ScopedUsers(t, stepped, alpha.TenantID), http.StatusOK)
}

func TestHTTP_Impersonation_RequiredUnenrolledRefused(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	p := permission.IdentityPermissions
	// A token of an operator with no factor: login forces enrolment first, so this is the backstop.
	op := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	alpha := f.RegisterAndLogin(t, "alpha")
	r := f.StartImpersonation(t, op, alpha.TenantID)
	if r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("an unenrolled operator in required: %d %s, want 403 step_up_required", r.Status, r.Body)
	}
}

func TestHTTP_StepUp_WrongCodeIs403AndCountsOnce(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	_, session, _ := f.EnrolledStaff(t)
	for _, want := range []int{9, 8} {
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/step-up", session.AccessToken, ports.MfaCodeOnlyRequest{Code: "000000"})
		if r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
			t.Fatalf("a wrong code: %d %s, want 403 mfa_code_invalid", r.Status, r.Body)
		}
		if h := r.Header.Get("WWW-Authenticate"); h != "" {
			t.Fatalf("a wrong code carries WWW-Authenticate %q: the BFF would refresh and replay it", h)
		}
		if left := hosttest.DecodeInto[ports.MfaCodeInvalidProblem](t, r.Body).AttemptsLeft; left != want {
			t.Fatalf("attempts_left %d, want %d (each wrong code counts once)", left, want)
		}
	}
}

func TestHTTP_StepUp_WrongCodeCountsTowardLockout(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff, session, _ := f.EnrolledStaff(t)
	var last hosttest.HttpResp
	for range 10 {
		last = f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/step-up", session.AccessToken, ports.MfaCodeOnlyRequest{Code: "000000"})
	}
	if last.Status != http.StatusLocked {
		t.Fatalf("the tenth wrong code: %d %s, want 423", last.Status, last.Body)
	}
	if r := f.LoginRaw(t, staff.Email, staff.Password); r.Status != http.StatusLocked {
		t.Fatalf("the password after the lock: %d %s, want 423", r.Status, r.Body)
	}
}

// Round 4: five wrong codes stand, then twenty come at once, half stepping up and half signing in. They share
// one count: only the five guesses left are checked, the codes lock once and the person is told once. The lock
// refuses a right code too, and LeadKart staff resetting the factor takes the count and the lock away.
func TestHTTP_MfaCodes_ParallelWrongCodesSetOneLockAndOneNotice(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff, session, secret := f.EnrolledStaff(t)
	challenges := [2]string{}
	for i := range challenges {
		challenges[i] = f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	}
	counts := adapters.NewMfaCodeCountsPG(f.Pool, pg.NewTransactor(f.Pool))
	for range mfa.CodesPerLock / 2 {
		if _, err := counts.Register(t.Context(), staff.PersonID, mfa.StandardCodeLockPolicy(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	var (
		wg    sync.WaitGroup
		start = make(chan struct{})
		got   [20]hosttest.HttpResp
	)
	for i := range got {
		wg.Go(func() {
			<-start
			if i%2 == 0 {
				got[i] = f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/step-up", session.AccessToken, ports.MfaCodeOnlyRequest{Code: "000000"})
				return
			}
			got[i] = f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: challenges[i/2%2], Code: "000000"})
		})
	}
	close(start)
	wg.Wait()
	wrong := 0
	for _, r := range got {
		switch {
		case hosttest.ErrCodeOf(r) == ports.ErrCodeMfaCodeInvalid:
			wrong++
		case r.Status != http.StatusLocked:
			t.Fatalf("a parallel wrong code: %d %s, want mfa_code_invalid or 423", r.Status, r.Body)
		}
	}
	if wrong >= mfa.CodesPerLock/2 {
		t.Fatalf("%d codes answered as wrong, want fewer than the five guesses left (the fifth locks)", wrong)
	}
	if c, err := counts.Get(t.Context(), staff.PersonID); err != nil || c.Failed != mfa.CodesPerLock || !c.LockedAt(time.Now()) {
		t.Fatalf("after the parallel codes: %+v (%v), want ten counted and a lock", c, err)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/step-up", session.AccessToken, ports.MfaCodeOnlyRequest{Code: hosttest.TotpAt(t, secret, time.Now().Add(30*time.Second))}); r.Status != http.StatusLocked {
		t.Fatalf("a right code during the lock: %d %s, want 423", r.Status, r.Body)
	}
	var told []identityevents.MfaCodeLockoutV1
	for _, e := range outboxOf[identityevents.MfaCodeLockoutV1](t, f) {
		if e.PersonID.String() == staff.PersonID {
			told = append(told, e)
		}
	}
	if len(told) != 1 || told[0].Streak != 1 {
		t.Fatalf("notices of the lock: %+v, want one, of streak 1", told)
	}

	_, op := resetOperator(t, f)
	f.WantStatus(t, "reset", f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+staff.PersonID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"}), http.StatusOK)
	if c, err := counts.Get(t.Context(), staff.PersonID); err != nil || c != (mfa.CodeCount{}) {
		t.Fatalf("after the reset: %+v (%v), want no count and no lock", c, err)
	}
}

// outboxOf drains the outbox and answers its events of type E, in order.
func outboxOf[E identityevents.Event](t *testing.T, f hosttest.HTTPFixture) []E {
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
func TestHTTP_MfaCodes_ARightCodeTellsOfFiveWrongOnes(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff, _, secret := f.EnrolledStaff(t)
	earlier := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	latest := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	counts := adapters.NewMfaCodeCountsPG(f.Pool, pg.NewTransactor(f.Pool))
	for range mfa.WrongCodesTold {
		if _, err := counts.Register(t.Context(), staff.PersonID, mfa.StandardCodeLockPolicy(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	f.WantStatus(t, "the right code", f.PostJSON(t, "/api/v1/auth/login/mfa",
		ports.MfaCodeRequest{MfaToken: latest, Code: hosttest.TotpAt(t, secret, time.Now().Add(30*time.Second))}), http.StatusOK)
	if r := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: earlier, Code: "000000"}); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaChallengeExpired {
		t.Fatalf("a wrong code on a challenge issued before the sign-in: %d %s, want 401 mfa_challenge_expired", r.Status, r.Body)
	}
	if c, err := counts.Get(t.Context(), staff.PersonID); err != nil || c != (mfa.CodeCount{}) {
		t.Fatalf("the count after both: %+v (%v), want none", c, err)
	}
	if told := outboxOf[identityevents.MfaWrongCodesV1](t, f); len(told) != 1 || told[0].WrongCodes != mfa.WrongCodesTold || told[0].AfterLock || told[0].PersonID.String() != staff.PersonID {
		t.Fatalf("told %+v, want the five, once", told)
	}
}

func TestHTTP_Refresh_CarriesStepUp(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	_, session, secret := f.EnrolledStaff(t)
	stepped := f.StepUp(t, session.AccessToken, secret)
	at := hosttest.TokenClaims(t, stepped)["step_up_at"]
	r := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: session.RefreshToken})
	f.WantStatus(t, "refresh", r, http.StatusOK)
	claims := hosttest.TokenClaims(t, hosttest.DecodeInto[ports.LoginResponse](t, r.Body).AccessToken)
	if claims["step_up_at"] != at {
		t.Fatalf("refreshed step_up_at %v, want %v", claims["step_up_at"], at)
	}
	amr, _ := claims["amr"].([]any)
	if len(amr) != 2 || amr[1] != "otp" {
		t.Fatalf("refreshed amr %v, want [pwd otp] (the sign-in's mfa_at)", amr)
	}
}

func TestHTTP_MeMfaEnrolmentConfirmation_AnswersCodesAndNoToken(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	_, session, held := f.EnrolledStaff(t)
	access := f.StepUp(t, session.AccessToken, held)
	en := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment", access, nil)
	f.WantStatus(t, "self enrolment (replacing the held factor)", en, http.StatusOK)
	secret := hosttest.DecodeInto[ports.MfaSecretResponse](t, en.Body).Secret
	c := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment/confirmation", access,
		ports.MfaCodeOnlyRequest{Code: hosttest.TotpAt(t, secret, time.Now())})
	f.WantStatus(t, "self confirmation", c, http.StatusOK)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(c.Body, &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	if !slices.Equal(keys, []string{"recovery_codes"}) || c.Header.Get("Set-Cookie") != "" {
		t.Fatalf("confirmation body keys %v, Set-Cookie %q: want exactly recovery_codes and no cookie", keys, c.Header.Get("Set-Cookie"))
	}
	if codes := hosttest.DecodeInto[ports.RecoveryCodesResponse](t, c.Body).RecoveryCodes; len(codes) != 10 {
		t.Fatalf("%d recovery codes, want 10", len(codes))
	}
	st := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/mfa", access, nil)
	f.WantStatus(t, "mfa status (this session is kept)", st, http.StatusOK)
	if v := hosttest.DecodeInto[ports.MeMfaResponse](t, st.Body); !v.Enrolled || !v.Required || v.RecoveryCodesLeft != 10 || v.ConfirmedAt == nil {
		t.Fatalf("status %+v, want enrolled with ten codes", v)
	}
}

// Review Focus 1, the middle leg (review sec2 M-11; round 2 item 5): a staff member who lost the
// authenticator steps up from Security with a recovery code (spent: it never steps up again), replaces
// the authenticator, and from then on only the new authenticator and the new codes sign in: the old
// authenticator and the old set (revoked with the factor they belonged to) are refused.
func TestHTTP_MeMfa_StepUpWithARecoveryCodeThenReplaceTheAuthenticator(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff := f.RegisterStaff(t, false)
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	lostSecret := f.Enrol(t, token).Secret
	enrolled := f.ConfirmEnrolment(t, token, lostSecret)
	if enrolled.Session == nil || len(enrolled.RecoveryCodes) != 10 {
		t.Fatalf("the enrolment answered %+v, want a session and ten codes", enrolled)
	}
	oldCodes, access := enrolled.RecoveryCodes, enrolled.Session.AccessToken

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/step-up", access, ports.MfaCodeOnlyRequest{Code: oldCodes[0]})
	f.WantStatus(t, "a step-up with a recovery code", r, http.StatusOK)
	stepped := hosttest.DecodeInto[ports.StepUpResponse](t, r.Body).AccessToken
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/step-up", stepped, ports.MfaCodeOnlyRequest{Code: oldCodes[0]}); r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
		t.Fatalf("the spent recovery code again: %d %s, want 403 mfa_code_invalid", r.Status, r.Body)
	}

	en := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment", stepped, nil)
	f.WantStatus(t, "replacing the authenticator after a recovery-code step-up", en, http.StatusOK)
	newSecret := hosttest.DecodeInto[ports.MfaSecretResponse](t, en.Body).Secret
	c := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment/confirmation", stepped,
		ports.MfaCodeOnlyRequest{Code: hosttest.TotpAt(t, newSecret, time.Now())})
	f.WantStatus(t, "the replacement's confirmation", c, http.StatusOK)
	newCodes := hosttest.DecodeInto[ports.RecoveryCodesResponse](t, c.Body).RecoveryCodes
	if len(newCodes) != 10 {
		t.Fatalf("%d new recovery codes, want 10", len(newCodes))
	}

	token = f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	next := time.Now().Add(30 * time.Second) // the confirmation spent the current step
	for what, code := range map[string]string{"the lost authenticator": hosttest.TotpAt(t, lostSecret, next), "an old recovery code": oldCodes[1]} {
		if r := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: code}); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
			t.Fatalf("%s at sign-in: %d %s, want 401 mfa_code_invalid", what, r.Status, r.Body)
		}
	}
	r = f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: hosttest.TotpAt(t, newSecret, next)})
	f.WantStatus(t, "the new authenticator at sign-in", r, http.StatusOK)
	hosttest.WantSecondFactorSession(t, hosttest.DecodeInto[ports.LoginResponse](t, r.Body))
}

// Review sec2 I-2: self enrolment is offered only to staff replacing a factor they hold; nothing in
// optional mode enrols an unenrolled person, and a company member is never offered it.
func TestHTTP_MeMfaEnrolment_NotOfferedWithoutAHeldFactor(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaOptional)
	staff := f.RegisterStaff(t, false)
	r := f.LoginRaw(t, staff.Email, staff.Password)
	f.WantStatus(t, "an unenrolled staff sign-in", r, http.StatusOK)
	access := hosttest.DecodeInto[ports.LoginResponse](t, r.Body).AccessToken
	if en := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment", access, nil); en.Status != http.StatusForbidden || hosttest.ErrCodeOf(en) != ports.ErrCodeMfaNotOffered {
		t.Fatalf("an unenrolled staff self enrolment: %d %s, want 403 mfa_not_offered", en.Status, en.Body)
	}
	co := f.RegisterAndLogin(t, "selfenrolco")
	if en := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/enrolment", co.AccessToken, nil); en.Status != http.StatusForbidden || hosttest.ErrCodeOf(en) != ports.ErrCodeMfaNotOffered {
		t.Fatalf("a company member's self enrolment: %d %s, want 403 mfa_not_offered", en.Status, en.Body)
	}
}

func TestHTTP_RecoveryCodes_RegenerateRevokesTheOldSet(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff, session, secret := f.EnrolledStaff(t)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/recovery-codes", session.AccessToken, nil); r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("regenerate without a step-up: %d %s, want 403 step_up_required", r.Status, r.Body)
	}
	stepped := f.StepUp(t, session.AccessToken, secret)
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/recovery-codes", stepped, nil)
	f.WantStatus(t, "regenerate", r, http.StatusOK)
	old := hosttest.DecodeInto[ports.RecoveryCodesResponse](t, r.Body).RecoveryCodes
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/me/mfa/recovery-codes", stepped, nil)
	f.WantStatus(t, "regenerate again", r, http.StatusOK)
	fresh := hosttest.DecodeInto[ports.RecoveryCodesResponse](t, r.Body).RecoveryCodes

	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	if r := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: old[0]}); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
		t.Fatalf("a code of the replaced set: %d %s, want 401 mfa_code_invalid", r.Status, r.Body)
	}
	f.WantStatus(t, "a code of the new set", f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: fresh[0]}), http.StatusOK)
}

func TestHTTP_Capabilities_ReportMfa(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	_, session, secret := f.EnrolledStaff(t)
	read := func(access string) ports.CapabilitiesMfaDto {
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", access, nil)
		f.WantStatus(t, "capabilities", r, http.StatusOK)
		var raw struct {
			Mfa map[string]any `json:"mfa"`
		}
		if err := json.Unmarshal(r.Body, &raw); err != nil {
			t.Fatalf("capabilities: %v", err)
		}
		if _, ok := raw.Mfa["step_up_at"]; !ok {
			t.Fatalf("capabilities mfa %v without step_up_at", raw.Mfa)
		}
		return hosttest.DecodeInto[struct {
			Mfa ports.CapabilitiesMfaDto `json:"mfa"`
		}](t, r.Body).Mfa
	}
	if v := read(session.AccessToken); !v.Required || !v.Enrolled || v.StepUpAt != nil {
		t.Fatalf("before a step-up: %+v, want required, enrolled, step_up_at null", v)
	}
	if v := read(f.StepUp(t, session.AccessToken, secret)); v.StepUpAt == nil || time.Since(*v.StepUpAt) > time.Minute {
		t.Fatalf("after a step-up: %+v, want step_up_at now (RFC 3339)", v)
	}
	co := f.RegisterAndLogin(t, "plainco")
	if v := read(co.AccessToken); v.Required || v.Enrolled || v.StepUpAt != nil {
		t.Fatalf("a company member: %+v, want false, false, null", v)
	}
}

// resetOperator is a super user holding the staff person permissions, stepped up just now (a staff
// target's factor is a super user's to reset, after a step-up in the last five minutes).
func resetOperator(t *testing.T, f hosttest.HTTPFixture) (string, string) {
	t.Helper()
	p := permission.IdentityPermissions
	id := ids.NewV7().String()
	return id, hosttest.MintOperatorJWTSteppedUp(t, f, id, []string{p.Platform.UsersManage, p.Platform.UsersView}, true, time.Now())
}

func TestHTTP_MfaReset_EndsSessionsAndForcesEnrolment(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff, session, _ := f.EnrolledStaff(t)
	_, op := resetOperator(t, f)
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+staff.PersonID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"})
	f.WantStatus(t, "reset", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.PersonDto](t, r.Body); got.ID != staff.PersonID || got.MfaEnrolled {
		t.Fatalf("reset answer %+v, want the person with mfa_enrolled false", got)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", session.AccessToken, nil); r.Status != http.StatusUnauthorized {
		t.Fatalf("the reset person's session: %d %s, want 401 (every session ends)", r.Status, r.Body)
	}
	if r := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: session.RefreshToken}); r.Status != http.StatusUnauthorized {
		t.Fatalf("the reset person's refresh: %d %s, want 401", r.Status, r.Body)
	}
	f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+staff.PersonID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"}); r.Status != http.StatusConflict || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaNotEnrolled {
		t.Fatalf("a second reset: %d %s, want 409 mfa_not_enrolled", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+staff.PersonID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "short"}); r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("a short reason: %d %s, want 422", r.Status, r.Body)
	}
}

func TestHTTP_MfaReset_RefusesOneself(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	id, op := resetOperator(t, f)
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+id+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"})
	if r.Status != http.StatusForbidden {
		t.Fatalf("a reset of oneself: %d %s, want 403", r.Status, r.Body)
	}
}

func TestHTTP_MfaReset_ReplaysThroughCommandID(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff, _, _ := f.EnrolledStaff(t)
	_, op := resetOperator(t, f)
	hdr := map[string]string{"X-Command-Id": ids.NewV7().String()}
	first := f.DoWithHeaders(t, http.MethodPost, "/api/v1/platform/persons/"+staff.PersonID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"}, hdr)
	f.WantStatus(t, "reset", first, http.StatusOK)
	again := f.DoWithHeaders(t, http.MethodPost, "/api/v1/platform/persons/"+staff.PersonID+"/mfa-resets", op,
		ports.MfaResetRequest{Reason: "lost phone, ticket 4412"}, hdr)
	if again.Status != http.StatusOK || again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
		t.Fatalf("the retry: %d %q %s, want the first answer replayed", again.Status, again.Header.Get("X-Idempotent-Replay"), again.Body)
	}
}

// scopeOperator is an operator holding the impersonation and scope permissions, signed in (a real
// session) with no step-up; it answers the person id and the access token.
func scopeOperator(t *testing.T, f hosttest.HTTPFixture) (string, string) {
	t.Helper()
	p := permission.IdentityPermissions
	id := ids.NewV7().String()
	return id, hosttest.MintOperatorJWTExact(t, f, id, []string{p.Platform.ImpersonationManage, p.Platform.TenantsView, p.Platform.UsersView}, false)
}
