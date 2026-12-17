package mfa

import (
	"crypto/subtle"
	"encoding/base32"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/hotp"
)

const (
	// Period is the length of one TOTP step (RFC 6238 default).
	Period = 30 * time.Second
	// Digits is the length of a code.
	Digits = 6
	// Skew is how many steps either side of now a code may come from.
	Skew = 1
	// RecoveryCodeCount is how many recovery codes a set holds.
	RecoveryCodeCount = 10
	// Issuer names LeadKart in an authenticator app.
	Issuer = "LeadKart"
	// KindTOTP is the one kind of factor there is.
	KindTOTP = "totp"
	// MinSecretSize is the shortest TOTP secret accepted (RFC 4226 §4: 128 bits at least; 160 advised).
	MinSecretSize = 16
	// MaxRevokeReason bounds a revocation's reason (the column's check).
	MaxRevokeReason = 500
)

// secretEncoding is the base32 an authenticator app reads (RFC 4648, no padding).
var secretEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// Factor is one TOTP factor of one person, with its live recovery codes. A person holds at most one
// live factor (confirmed and unrevoked) and at most one pending factor (unconfirmed and unrevoked):
// a factor starts pending (enrolled at sign-in, or from the account page in place of the live one) and
// is confirmed by a first good code; a pending factor never satisfies a sign-in or a gate, and a
// revoked factor verifies nothing.
//
// The secret is held only sealed (the [SecretBox] seals it, bound to its key, the factor and the
// person): it is opened to check a code ([Factor.Verify], [Factor.Confirm]) or to show it once at
// enrolment ([Factor.OpenSecret]), and never to revoke, list or count, so a factor whose key is gone
// can still be revoked and reset (review sec1 I2). No print or log form carries it.
type Factor struct {
	id                   string
	personID             string
	enrolmentChallengeID string
	keyID                string
	sealed               []byte
	createdAt            time.Time
	confirmedAt          time.Time
	lastUsedStep         int64
	stepUsed             bool
	revokedAt            time.Time
	revokeReason         string
	revokedBy            string
	codeLockStreak       int
	codes                []RecoveryCode
}

// FactorRecord is a stored factor as the repository reads it: the secret still sealed. Zero times
// are unset; LastUsedStep counts only when StepUsed.
type FactorRecord struct {
	ID, PersonID, EnrolmentChallengeID string
	KeyID                              string
	SealedSecret                       []byte
	CreatedAt, ConfirmedAt             time.Time
	LastUsedStep                       int64
	StepUsed                           bool
	RevokedAt                          time.Time
	RevokeReason, RevokedBy            string
	CodeLockStreak                     int
	Codes                              []RecoveryCode
}

// NewFactor enrols a pending factor of personID with secret (raw bytes, at least [MinSecretSize]),
// sealed at once by box. challengeID is the sign-in challenge that enrolled it ("" from the account
// page): the same challenge gets the same factor back. id is given by the caller.
func NewFactor(id, personID, challengeID string, secret []byte, box SecretBox, now time.Time) (*Factor, error) {
	if id == "" || personID == "" || box == nil {
		return nil, fmt.Errorf("%w: id, person and box required", ErrInvalidFactor)
	}
	if len(secret) < MinSecretSize {
		return nil, fmt.Errorf("%w: secret shorter than %d bytes", ErrInvalidFactor, MinSecretSize)
	}
	f := &Factor{id: id, personID: personID, enrolmentChallengeID: challengeID, createdAt: now.UTC()}
	keyID, sealed, err := box.Seal(secret, f.sealContext())
	if err != nil {
		return nil, fmt.Errorf("mfa: seal the secret: %w", err)
	}
	f.keyID, f.sealed = keyID, sealed
	return f, nil
}

// UnmarshalFactorFromDB rehydrates a stored factor; no validation, no events, nothing opened.
func UnmarshalFactorFromDB(r FactorRecord) *Factor {
	return &Factor{
		id: r.ID, personID: r.PersonID, enrolmentChallengeID: r.EnrolmentChallengeID, keyID: r.KeyID,
		sealed: r.SealedSecret, createdAt: r.CreatedAt.UTC(), confirmedAt: utcOrZero(r.ConfirmedAt),
		lastUsedStep: r.LastUsedStep, stepUsed: r.StepUsed, revokedAt: utcOrZero(r.RevokedAt),
		revokeReason: r.RevokeReason, revokedBy: r.RevokedBy, codeLockStreak: r.CodeLockStreak, codes: r.Codes,
	}
}

// sealContext is the additional data the secret is sealed under (the box adds its key id): the factor
// and its person, so a ciphertext copied onto another row does not open (review sec1 M3).
func (f *Factor) sealContext() []byte {
	return []byte("leadkart/mfa-factor/v1|" + f.id + "|" + f.personID)
}

// OpenSecret opens the secret: to check a code, or to show it once while the factor is pending.
// [ErrSecretUnreadable] when its key is not configured or the ciphertext does not open.
func (f *Factor) OpenSecret(box SecretBox) ([]byte, error) {
	plain, err := box.Open(f.keyID, f.sealed, f.sealContext())
	if err != nil {
		return nil, fmt.Errorf("%w: factor %s, key %q", ErrSecretUnreadable, f.id, f.keyID)
	}
	return plain, nil
}

// SealedSecret is the key id and the ciphertext the store keeps.
func (f *Factor) SealedSecret() (keyID string, sealed []byte) {
	return f.keyID, append([]byte(nil), f.sealed...)
}

// Reseal seals the secret again under box's front key when another key sealed it, and reports
// whether it did (review sec1 I2: an old key retires once nothing it sealed is live).
func (f *Factor) Reseal(box SecretBox) (bool, error) {
	if f.keyID == box.FrontKeyID() {
		return false, nil
	}
	plain, err := f.OpenSecret(box)
	if err != nil {
		return false, err
	}
	keyID, sealed, err := box.Seal(plain, f.sealContext())
	if err != nil {
		return false, fmt.Errorf("mfa: reseal: %w", err)
	}
	f.keyID, f.sealed = keyID, sealed
	return true, nil
}

// Confirm accepts the first good code of an unconfirmed factor and records its step.
func (f *Factor) Confirm(code string, box SecretBox, now time.Time) error {
	if f.IsRevoked() {
		return ErrRevoked
	}
	if f.IsConfirmed() {
		return ErrAlreadyConfirmed
	}
	if err := f.acceptStep(code, box, now); err != nil {
		return err
	}
	f.confirmedAt = now.UTC()
	return nil
}

// Verify accepts a code of a confirmed factor from a step in now-[Skew]..now+[Skew] not used before,
// and records the step: a code is good once.
func (f *Factor) Verify(code string, box SecretBox, now time.Time) error {
	if f.IsRevoked() {
		return ErrRevoked
	}
	if !f.IsConfirmed() {
		return ErrNotConfirmed
	}
	return f.acceptStep(code, box, now)
}

// acceptStep finds the step in the window code belongs to, refuses one at or before the last used step,
// and records it.
func (f *Factor) acceptStep(code string, box SecretBox, now time.Time) error {
	code = strings.TrimSpace(code)
	if len(code) != Digits {
		return ErrCodeInvalid
	}
	plain, err := f.OpenSecret(box)
	if err != nil {
		return err
	}
	current := now.Unix() / int64(Period/time.Second)
	secret := secretEncoding.EncodeToString(plain)
	for step := current - Skew; step <= current+Skew; step++ {
		if step < 0 || (f.stepUsed && step <= f.lastUsedStep) {
			continue
		}
		want, err := hotp.GenerateCodeCustom(secret, uint64(step), hotp.ValidateOpts{Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err != nil {
			return fmt.Errorf("mfa: code for step: %w", err)
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			f.lastUsedStep, f.stepUsed = step, true
			return nil
		}
	}
	return ErrCodeInvalid
}

// Revoke ends the factor and its recovery codes, for reason, by the person by (the holder, or the
// staff member who reset it).
func (f *Factor) Revoke(reason, by string, now time.Time) error {
	if f.IsRevoked() {
		return ErrRevoked
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > MaxRevokeReason || by == "" {
		return fmt.Errorf("%w: a revocation needs a reason of at most %d bytes and who made it", ErrInvalidFactor, MaxRevokeReason)
	}
	f.revokedAt, f.revokeReason, f.revokedBy = now.UTC(), reason, by
	for i := range f.codes {
		f.codes[i].revoke(now)
	}
	return nil
}

// ReplaceRecoveryCodes revokes every live recovery code and gives the factor the set hashed, made
// under keyID ([NewRecoveryCodes]).
func (f *Factor) ReplaceRecoveryCodes(keyID string, hashed [][]byte, now time.Time) error {
	if f.IsRevoked() {
		return ErrRevoked
	}
	if keyID == "" || len(hashed) != RecoveryCodeCount {
		return fmt.Errorf("%w: a recovery set is %d codes under a named key", ErrInvalidFactor, RecoveryCodeCount)
	}
	for i := range f.codes {
		f.codes[i].revoke(now)
	}
	for _, h := range hashed {
		f.codes = append(f.codes, RecoveryCode{keyID: keyID, hmac: append([]byte(nil), h...), createdAt: now.UTC()})
	}
	return nil
}

// UseRecoveryCode spends the live code candidates names (key id → HMAC of the typed code under that
// key, [RecoveryCandidates]) and reports whether there was one. A revoked factor has none.
func (f *Factor) UseRecoveryCode(candidates map[string][]byte, now time.Time) bool {
	if f.IsRevoked() {
		return false
	}
	for i := range f.codes {
		c := &f.codes[i]
		sum, ok := candidates[c.keyID]
		if ok && c.IsLive() && subtle.ConstantTimeCompare(sum, c.hmac) == 1 {
			c.usedAt = now.UTC()
			return true
		}
	}
	return false
}

// OTPAuthURI is the otpauth:// URI an authenticator app scans for secret, account naming the person.
func OTPAuthURI(account string, secret []byte) string {
	q := url.Values{}
	q.Set("secret", secretEncoding.EncodeToString(secret))
	q.Set("issuer", Issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", strconv.Itoa(Digits))
	q.Set("period", strconv.Itoa(int(Period/time.Second)))
	u := url.URL{Scheme: "otpauth", Host: KindTOTP, Path: "/" + Issuer + ":" + account, RawQuery: q.Encode()}
	return u.String()
}

// ID is the factor's id.
func (f *Factor) ID() string { return f.id }

// PersonID is the holder.
func (f *Factor) PersonID() string { return f.personID }

// EnrolmentChallengeID is the sign-in challenge that enrolled the factor, or "".
func (f *Factor) EnrolmentChallengeID() string { return f.enrolmentChallengeID }

// CreatedAt is when it was enrolled.
func (f *Factor) CreatedAt() time.Time { return f.createdAt }

// ConfirmedAt is when it was confirmed, zero before.
func (f *Factor) ConfirmedAt() time.Time { return f.confirmedAt }

// IsConfirmed reports whether a first good code confirmed it.
func (f *Factor) IsConfirmed() bool { return !f.confirmedAt.IsZero() }

// IsLive reports whether it is confirmed and unrevoked: the factor a sign-in and every gate ask for.
func (f *Factor) IsLive() bool { return f.IsConfirmed() && !f.IsRevoked() }

// IsPending reports whether it waits for its first code: unconfirmed and unrevoked.
func (f *Factor) IsPending() bool { return !f.IsConfirmed() && !f.IsRevoked() }

// KeyID is the key its secret is sealed under.
func (f *Factor) KeyID() string { return f.keyID }

// CodeLockStreak is how many second-factor locks in a row its holder's sign-ins tripped since the last
// successful one.
func (f *Factor) CodeLockStreak() int { return f.codeLockStreak }

// RecordCodeLock counts one more second-factor lock in the streak.
func (f *Factor) RecordCodeLock() { f.codeLockStreak++ }

// ClearCodeLockStreak ends the streak after a successful sign-in; reports whether there was one.
func (f *Factor) ClearCodeLockStreak() bool {
	had := f.codeLockStreak > 0
	f.codeLockStreak = 0
	return had
}

// LastUsedStep is the last step a code was accepted from, and whether there was one.
func (f *Factor) LastUsedStep() (int64, bool) { return f.lastUsedStep, f.stepUsed }

// RevokedAt is when it was revoked, zero while live.
func (f *Factor) RevokedAt() time.Time { return f.revokedAt }

// RevokeReason is why it was revoked, "" while live.
func (f *Factor) RevokeReason() string { return f.revokeReason }

// RevokedBy is who revoked it, "" while live.
func (f *Factor) RevokedBy() string { return f.revokedBy }

// IsRevoked reports whether it was revoked.
func (f *Factor) IsRevoked() bool { return !f.revokedAt.IsZero() }

// RecoveryCodes are the codes the factor carries: those loaded live and those added since.
func (f *Factor) RecoveryCodes() []RecoveryCode { return append([]RecoveryCode(nil), f.codes...) }

// RecoveryCodesLeft counts the live recovery codes.
func (f *Factor) RecoveryCodesLeft() int {
	n := 0
	for _, c := range f.codes {
		if c.IsLive() {
			n++
		}
	}
	return n
}

func utcOrZero(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

// TOTPCodePattern and RecoveryCodePattern are the two shapes one code field takes (spec "API
// contract sketch"; api/openapi.yaml MfaCode states both): six digits, or a recovery code (case,
// spaces and the dash ignored).
const (
	TOTPCodePattern     = `^[0-9]{6}$`
	RecoveryCodePattern = `^[a-z2-7]{5}-?[a-z2-7]{5}$`
)

var (
	totpCodeFormat     = regexp.MustCompile(TOTPCodePattern)
	recoveryCodeFormat = regexp.MustCompile(RecoveryCodePattern)
)

// Authenticate checks code, a TOTP code or a recovery code told apart by format, against a confirmed
// factor at now: a TOTP step is accepted once ([Factor.Verify]), a recovery code is spent
// ([Factor.UseRecoveryCode]). recovery reports a recovery code was spent. Anything else is
// [ErrCodeInvalid] (a revoked or unconfirmed factor answers its own error).
func (f *Factor) Authenticate(code string, box SecretBox, now time.Time) (recovery bool, err error) {
	code = strings.TrimSpace(code)
	switch {
	case totpCodeFormat.MatchString(code):
		return false, f.Verify(code, box, now)
	case recoveryCodeFormat.MatchString(strings.ToLower(code)):
		if f.IsRevoked() {
			return false, ErrRevoked
		}
		if !f.IsConfirmed() {
			return false, ErrNotConfirmed
		}
		if f.UseRecoveryCode(RecoveryCandidates(code, box), now) {
			return true, nil
		}
	}
	return false, ErrCodeInvalid
}

// EncodeSecret is a secret as authenticator apps take it typed in: base32, no padding.
func EncodeSecret(secret []byte) string { return secretEncoding.EncodeToString(secret) }

// MaxCodeLock caps a second-factor lock (review sec2 I-3).
const MaxCodeLock = 24 * time.Hour

// CodeLockFor is how long the lock a code attempt trips lasts after streak consecutive locks: base,
// doubled per lock in the streak, at most [MaxCodeLock] (review sec2 I-3: 15 min, 30, 60, 120, ...).
func CodeLockFor(base time.Duration, streak int) time.Duration {
	d := base
	for range max(streak, 0) {
		if d >= MaxCodeLock {
			break
		}
		d *= 2
	}
	return min(d, MaxCodeLock)
}

// String names the factor and its state, never its secret or a code.
func (f *Factor) String() string {
	return fmt.Sprintf("mfa.Factor{id:%s person:%s key:%s confirmed:%t revoked:%t codes_left:%d secret:[REDACTED]}",
		f.id, f.personID, f.keyID, f.IsConfirmed(), f.IsRevoked(), f.RecoveryCodesLeft())
}

// GoString is [Factor.String]: %#v never prints the fields.
func (f *Factor) GoString() string { return f.String() }

// Format prints [Factor.String] for every verb, so no verb reaches the fields.
func (f *Factor) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, f.String()) }

// MarshalText is the factor in a log line or a JSON body, without its secret or codes: slog's text
// and JSON handlers both use it (the domain does not import log/slog, ADR 0047, so no LogValue).
func (f *Factor) MarshalText() ([]byte, error) { return []byte(f.String()), nil }

// String names the stored factor and its state, never its sealed secret or a code's HMAC.
func (r FactorRecord) String() string {
	return fmt.Sprintf("mfa.FactorRecord{id:%s person:%s key:%s confirmed:%t revoked:%t codes:%d secret:[REDACTED]}",
		r.ID, r.PersonID, r.KeyID, !r.ConfirmedAt.IsZero(), !r.RevokedAt.IsZero(), len(r.Codes))
}

// GoString is [FactorRecord.String].
func (r FactorRecord) GoString() string { return r.String() }

// Format prints [FactorRecord.String] for every verb.
func (r FactorRecord) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }

// MarshalText is the record in a log line, without its sealed secret (see [Factor.MarshalText]).
func (r FactorRecord) MarshalText() ([]byte, error) { return []byte(r.String()), nil }
