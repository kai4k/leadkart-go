package identitytest

import (
	"crypto/rand"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

// mfaContractNow is the contract's clock: every factor is made, confirmed and used at it.
var mfaContractNow = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

// mfaContractSecret is every contract factor's TOTP secret (20 bytes).
var mfaContractSecret = []byte("contract secret 20b!")

// mfaRig is one case's repository, the box its factors are sealed with and the person maker.
type mfaRig struct {
	repo      mfa.Repository
	box       mfa.SecretBox
	newPerson func(*testing.T) string
}

// mfaCase is one case of the repository contract.
type mfaCase struct {
	name string
	run  func(t *testing.T, r mfaRig)
}

// MfaRepositoryContract is the behaviour every [mfa.Repository] shares (review sec1 M10, round 2 item
// 4), one subtest a case over a fresh repository from newRepo: the factor read back whole, a pending
// factor never live, one live and one pending factor per person, UpdateByID writing only on true, a
// recovery code spent once, a TOTP step accepted once after a reload, and a revoked factor out of every
// read. box seals the factors; newPerson answers a person the repository can hold a factor for (the
// Postgres one needs the row). A repository may hold rows of earlier cases, so each case uses its own
// people. Cases run one after another.
//
// Concurrency is not part of it: the fake is single-owner (TDL canon, TestArch_FakeRepositoryHasNoSync),
// and the row lock that serialises two updates of one factor is pinned on Postgres alone
// (TestMfaRepositoryPG_RecoveryCodeUsedOnce, TestMfaRepositoryPG_TotpStepSpentOnceAcrossInstances).
func MfaRepositoryContract(t *testing.T, box mfa.SecretBox, newRepo func() mfa.Repository, newPerson func(*testing.T) string) {
	t.Helper()
	for _, c := range []mfaCase{
		{"a pending factor is read back whole and is never live", pendingReadBackNeverLive},
		{"a confirmation makes the factor live and keeps its step", confirmationKeepsTheStep},
		{"a person holds one live and one pending factor at most", oneLiveOnePending},
		{"UpdateByID stores only what fn answers true for", updateOnlyOnTrue},
		{"a recovery code is spent once and only live codes load", recoveryCodeOnce},
		{"a revoked factor frees its slot and leaves every read", revokedLeavesEveryRead},
	} {
		t.Run(c.name, func(t *testing.T) { c.run(t, mfaRig{repo: newRepo(), box: box, newPerson: newPerson}) }) // arch-test:serial — the cases share one repository's store
	}
}

// pending is a new pending factor of person enrolled by challenge, not yet stored.
func (r mfaRig) pending(t *testing.T, person, challenge string) *mfa.Factor {
	t.Helper()
	f, err := mfa.NewFactor(mfa.ID(uuid.NewString()), person, challenge, mfaContractSecret, r.box, mfaContractNow)
	if err != nil {
		t.Fatalf("NewFactor: %v", err)
	}
	return f
}

// live is a new factor of person confirmed with the code of mfaContractNow, not yet stored.
func (r mfaRig) live(t *testing.T, person string) *mfa.Factor {
	t.Helper()
	f := r.pending(t, person, "")
	if err := f.Confirm(mfaContractCode(t), r.box, mfaContractNow); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	return f
}

// add stores f.
func (r mfaRig) add(t *testing.T, f *mfa.Factor) {
	t.Helper()
	if err := r.repo.Add(t.Context(), f); err != nil {
		t.Fatalf("Add: %v", err)
	}
}

// update runs fn on the stored factor id and wants it to succeed.
func (r mfaRig) update(t *testing.T, id mfa.ID, fn func(*mfa.Factor) (bool, error)) {
	t.Helper()
	if err := r.repo.UpdateByID(t.Context(), id, fn); err != nil {
		t.Fatalf("UpdateByID: %v", err)
	}
}

// withCodes stores ten fresh recovery codes on the factor id and answers them in plain.
func (r mfaRig) withCodes(t *testing.T, id mfa.ID) []string {
	t.Helper()
	plain, keyID, hashed, err := mfa.NewRecoveryCodes(rand.Reader, r.box)
	if err != nil {
		t.Fatalf("NewRecoveryCodes: %v", err)
	}
	r.update(t, id, func(f *mfa.Factor) (bool, error) { return true, f.ReplaceRecoveryCodes(keyID, hashed, mfaContractNow) })
	return plain
}

// useCode spends the recovery code on the stored factor id and reports whether it was live.
func (r mfaRig) useCode(t *testing.T, id mfa.ID, code string) bool {
	t.Helper()
	var used bool
	r.update(t, id, func(f *mfa.Factor) (bool, error) {
		used = f.UseRecoveryCode(mfa.RecoveryCandidates(code, r.box), mfaContractNow)
		return used, nil
	})
	return used
}

func mfaContractCode(t *testing.T) string {
	t.Helper()
	code, err := totp.GenerateCodeCustom(mfa.EncodeSecret(mfaContractSecret), mfaContractNow, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatalf("totp: %v", err)
	}
	return code
}

func wantNotFound(t *testing.T, what string, _ *mfa.Factor, err error) {
	t.Helper()
	if !errors.Is(err, mfa.ErrFactorNotFound) {
		t.Fatalf("%s: %v, want ErrFactorNotFound", what, err)
	}
}

func pendingReadBackNeverLive(t *testing.T, r mfaRig) {
	t.Helper()
	person, other := r.newPerson(t), r.newPerson(t)
	challenge := "jti-" + uuid.NewString()
	f := r.pending(t, person, challenge)
	r.add(t, f)

	got, err := r.repo.GetPending(t.Context(), person)
	if err != nil {
		t.Fatalf("GetPending: %v", err)
	}
	wantKey, wantSealed := f.SealedSecret()
	gotKey, gotSealed := got.SealedSecret()
	if got.ID() != f.ID() || got.PersonID() != person || got.EnrolmentChallengeID() != challenge || gotKey != wantKey ||
		!slices.Equal(gotSealed, wantSealed) || !got.CreatedAt().Equal(mfaContractNow) || got.IsConfirmed() || got.IsRevoked() {
		t.Fatalf("read back %v, want the factor stored", got)
	}
	if secret, err := got.OpenSecret(r.box); err != nil || !slices.Equal(secret, mfaContractSecret) {
		t.Fatalf("the read-back secret does not open to the stored one: %v", err)
	}
	f2, err := r.repo.GetLive(t.Context(), person)
	wantNotFound(t, "GetLive of a pending factor", f2, err)
	if f2, err := r.repo.GetForChallenge(t.Context(), person, challenge); err != nil || f2.ID() != f.ID() {
		t.Fatalf("GetForChallenge of its challenge: %v, %v; want the factor", f2, err)
	}
	f2, err = r.repo.GetForChallenge(t.Context(), person, "jti-another")
	wantNotFound(t, "GetForChallenge of another challenge", f2, err)
	f2, err = r.repo.GetForChallenge(t.Context(), person, "")
	wantNotFound(t, "GetForChallenge of no challenge", f2, err)
	f2, err = r.repo.GetForChallenge(t.Context(), other, challenge)
	wantNotFound(t, "GetForChallenge of another person", f2, err)
	f2, err = r.repo.GetPending(t.Context(), other)
	wantNotFound(t, "GetPending of another person", f2, err)
}

func confirmationKeepsTheStep(t *testing.T, r mfaRig) {
	t.Helper()
	person := r.newPerson(t)
	f := r.pending(t, person, "jti-"+uuid.NewString())
	r.add(t, f)
	r.update(t, f.ID(), func(f *mfa.Factor) (bool, error) { return true, f.Confirm(mfaContractCode(t), r.box, mfaContractNow) })

	got, err := r.repo.GetLive(t.Context(), person)
	if err != nil || got.ID() != f.ID() || !got.ConfirmedAt().Equal(mfaContractNow) {
		t.Fatalf("GetLive after the confirmation: %v, %v; want the factor confirmed at the contract's clock", got, err)
	}
	if step, used := got.LastUsedStep(); !used || step != mfaContractNow.Unix()/30 {
		t.Fatalf("the confirmation's step %d (%v), want %d kept", step, used, mfaContractNow.Unix()/30)
	}
	f2, err := r.repo.GetPending(t.Context(), person)
	wantNotFound(t, "GetPending after the confirmation", f2, err)
	var again error
	if err := r.repo.UpdateByID(t.Context(), f.ID(), func(f *mfa.Factor) (bool, error) {
		again = f.Verify(mfaContractCode(t), r.box, mfaContractNow)
		return again == nil, nil
	}); err != nil {
		t.Fatalf("UpdateByID: %v", err)
	}
	if !errors.Is(again, mfa.ErrCodeInvalid) {
		t.Fatalf("the confirmation's code again after a reload: %v, want ErrCodeInvalid (a step is good once)", again)
	}
}

func oneLiveOnePending(t *testing.T, r mfaRig) {
	t.Helper()
	person := r.newPerson(t)
	r.add(t, r.live(t, person))
	if err := r.repo.Add(t.Context(), r.live(t, person)); !errors.Is(err, mfa.ErrLiveFactorExists) {
		t.Fatalf("a second live factor: %v, want ErrLiveFactorExists", err)
	}
	replacement := r.pending(t, person, "")
	r.add(t, replacement) // a pending replacement waits beside the live factor
	if err := r.repo.Add(t.Context(), r.pending(t, person, "")); !errors.Is(err, mfa.ErrPendingFactorExists) {
		t.Fatalf("a second pending factor: %v, want ErrPendingFactorExists", err)
	}
	err := r.repo.UpdateByID(t.Context(), replacement.ID(), func(f *mfa.Factor) (bool, error) {
		return true, f.Confirm(mfaContractCode(t), r.box, mfaContractNow)
	})
	if !errors.Is(err, mfa.ErrLiveFactorExists) {
		t.Fatalf("confirming the replacement beside the live factor: %v, want ErrLiveFactorExists", err)
	}
	if got, err := r.repo.GetPending(t.Context(), person); err != nil || got.ID() != replacement.ID() || got.IsConfirmed() {
		t.Fatalf("the refused confirmation: %v, %v; want the replacement still pending", got, err)
	}
}

func updateOnlyOnTrue(t *testing.T, r mfaRig) {
	t.Helper()
	f := r.live(t, r.newPerson(t))
	r.add(t, f)
	revoke := func(f *mfa.Factor) {
		if err := f.Revoke("contract", f.PersonID(), mfaContractNow); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
	}
	r.update(t, f.ID(), func(f *mfa.Factor) (bool, error) {
		revoke(f)
		return false, nil
	})
	boom := errors.New("contract: fn failed")
	if err := r.repo.UpdateByID(t.Context(), f.ID(), func(f *mfa.Factor) (bool, error) {
		revoke(f)
		return true, boom
	}); !errors.Is(err, boom) {
		t.Fatalf("fn's error: %v, want it answered", err)
	}
	if got, err := r.repo.GetLive(t.Context(), f.PersonID()); err != nil || got.IsRevoked() {
		t.Fatalf("after a false and a failed fn: %v (%v), want the factor as it was (nothing stored)", got, err)
	}
	r.update(t, f.ID(), func(f *mfa.Factor) (bool, error) {
		revoke(f)
		return true, nil
	})
	got, err := r.repo.GetLive(t.Context(), f.PersonID())
	wantNotFound(t, "GetLive after a true fn revoked it", got, err)
	if err := r.repo.UpdateByID(t.Context(), mfa.ID(uuid.NewString()), func(*mfa.Factor) (bool, error) { return true, nil }); !errors.Is(err, mfa.ErrFactorNotFound) {
		t.Fatalf("UpdateByID of no factor: %v, want ErrFactorNotFound", err)
	}
}

func recoveryCodeOnce(t *testing.T, r mfaRig) {
	t.Helper()
	f := r.live(t, r.newPerson(t))
	r.add(t, f)
	first := r.withCodes(t, f.ID())
	if !r.useCode(t, f.ID(), first[0]) {
		t.Fatal("a fresh recovery code was refused")
	}
	if r.useCode(t, f.ID(), first[0]) {
		t.Fatal("a spent recovery code was accepted again after a reload")
	}
	got, err := r.repo.GetLive(t.Context(), f.PersonID())
	if err != nil || got.RecoveryCodesLeft() != mfa.RecoveryCodeCount-1 || len(got.RecoveryCodes()) != mfa.RecoveryCodeCount-1 {
		t.Fatalf("after one spent: %v (%v), want %d live codes and only live codes loaded", got, err, mfa.RecoveryCodeCount-1)
	}
	second := r.withCodes(t, f.ID())
	if r.useCode(t, f.ID(), first[1]) {
		t.Fatal("a replaced recovery code was accepted")
	}
	if !r.useCode(t, f.ID(), second[1]) {
		t.Fatal("a code of the new set was refused")
	}
}

func revokedLeavesEveryRead(t *testing.T, r mfaRig) {
	t.Helper()
	person := r.newPerson(t)
	f := r.live(t, person)
	r.add(t, f)
	r.withCodes(t, f.ID())
	r.update(t, f.ID(), func(f *mfa.Factor) (bool, error) { return true, f.Revoke("reset by support", person, mfaContractNow) })
	got, err := r.repo.GetLive(t.Context(), person)
	wantNotFound(t, "GetLive of a revoked factor", got, err)
	var seen *mfa.Factor
	r.update(t, f.ID(), func(f *mfa.Factor) (bool, error) {
		seen = f
		return false, nil
	})
	if !seen.IsRevoked() || seen.RevokeReason() != "reset by support" || seen.RecoveryCodesLeft() != 0 {
		t.Fatalf("UpdateByID of a revoked factor saw %v, want it revoked with its reason and no live code", seen)
	}
	next := r.live(t, person)
	r.add(t, next) // the revoked factor freed the live slot
	if got, err := r.repo.GetLive(t.Context(), person); err != nil || got.ID() != next.ID() {
		t.Fatalf("GetLive after a new factor: %v, %v; want the new one", got, err)
	}
}
