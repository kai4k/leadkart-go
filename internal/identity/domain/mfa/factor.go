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
// live (unrevoked) factor. It starts unconfirmed (enrolled at sign-in or from the account page) and is
// confirmed by a first good code; a revoked factor verifies nothing.
type Factor struct {
	id                   string
	personID             string
	enrolmentChallengeID string
	secret               []byte
	createdAt            time.Time
	confirmedAt          time.Time
	lastUsedStep         int64
	stepUsed             bool
	revokedAt            time.Time
	revokeReason         string
	revokedBy            string
	codes                []RecoveryCode
}

// NewFactor enrols an unconfirmed factor of personID with secret (raw bytes, at least [MinSecretSize]).
// challengeID is the sign-in challenge that enrolled it ("" from the account page): the same challenge
// gets the same factor back. id is given by the caller.
func NewFactor(id, personID, challengeID string, secret []byte, now time.Time) (*Factor, error) {
	if id == "" || personID == "" {
		return nil, fmt.Errorf("%w: id and person required", ErrInvalidFactor)
	}
	if len(secret) < MinSecretSize {
		return nil, fmt.Errorf("%w: secret shorter than %d bytes", ErrInvalidFactor, MinSecretSize)
	}
	return &Factor{
		id: id, personID: personID, enrolmentChallengeID: challengeID,
		secret: append([]byte(nil), secret...), createdAt: now.UTC(),
	}, nil
}

// UnmarshalFactorFromDB rehydrates a stored factor; no validation, no events. confirmedAt and revokedAt are
// zero when unset; lastUsedStep counts only when stepUsed.
func UnmarshalFactorFromDB(id, personID, challengeID string, secret []byte, createdAt, confirmedAt time.Time,
	lastUsedStep int64, stepUsed bool, revokedAt time.Time, revokeReason, revokedBy string, codes []RecoveryCode,
) *Factor {
	return &Factor{
		id: id, personID: personID, enrolmentChallengeID: challengeID, secret: secret,
		createdAt: createdAt.UTC(), confirmedAt: utcOrZero(confirmedAt), lastUsedStep: lastUsedStep, stepUsed: stepUsed,
		revokedAt: utcOrZero(revokedAt), revokeReason: revokeReason, revokedBy: revokedBy, codes: codes,
	}
}

// Confirm accepts the first good code of an unconfirmed factor and records its step.
func (f *Factor) Confirm(code string, now time.Time) error {
	if f.IsRevoked() {
		return ErrRevoked
	}
	if f.IsConfirmed() {
		return ErrAlreadyConfirmed
	}
	if err := f.acceptStep(code, now); err != nil {
		return err
	}
	f.confirmedAt = now.UTC()
	return nil
}

// Verify accepts a code of a confirmed factor from a step in now-[Skew]..now+[Skew] not used before,
// and records the step: a code is good once.
func (f *Factor) Verify(code string, now time.Time) error {
	if f.IsRevoked() {
		return ErrRevoked
	}
	if !f.IsConfirmed() {
		return ErrNotConfirmed
	}
	return f.acceptStep(code, now)
}

// acceptStep finds the step in the window code belongs to, refuses one at or before the last used step,
// and records it.
func (f *Factor) acceptStep(code string, now time.Time) error {
	code = strings.TrimSpace(code)
	if len(code) != Digits {
		return ErrCodeInvalid
	}
	current := now.Unix() / int64(Period/time.Second)
	secret := secretEncoding.EncodeToString(f.secret)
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

// OTPAuthURI is the otpauth:// URI an authenticator app scans, account naming the person.
func (f *Factor) OTPAuthURI(account string) string {
	q := url.Values{}
	q.Set("secret", secretEncoding.EncodeToString(f.secret))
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

// Secret is a copy of the raw TOTP secret (the store seals it).
func (f *Factor) Secret() []byte { return append([]byte(nil), f.secret...) }

// CreatedAt is when it was enrolled.
func (f *Factor) CreatedAt() time.Time { return f.createdAt }

// ConfirmedAt is when it was confirmed, zero before.
func (f *Factor) ConfirmedAt() time.Time { return f.confirmedAt }

// IsConfirmed reports whether a first good code confirmed it.
func (f *Factor) IsConfirmed() bool { return !f.confirmedAt.IsZero() }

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
		return false, f.Verify(code, now)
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
