// Package mfa is a staff member's second factor (production lane, spec call 8): one TOTP factor per
// person (RFC 6238, 30 s steps, 6 digits, one step either side, a step used once) and ten single-use
// recovery codes. The TOTP secret is sealed at rest by a [SecretBox] (AES-256-GCM under the MFA
// keyring); a recovery code is kept only as an HMAC under a key of the same keyring, with the key's id,
// so a key rotation (adding a key in front) keeps every issued code working while its key stays
// configured.
package mfa

import "errors"

// ErrFactorNotFound is returned when a person has no live factor, or none for the challenge asked.
var ErrFactorNotFound = errors.New("mfa: factor not found")

// ErrLiveFactorExists is returned when a person who already holds a live factor is given another.
var ErrLiveFactorExists = errors.New("mfa: the person already holds a live factor")

// ErrCodeInvalid is a code that does not match a step in the window, or matches one already used.
var ErrCodeInvalid = errors.New("mfa: code invalid")

// ErrAlreadyConfirmed is a confirmation of a factor that is confirmed.
var ErrAlreadyConfirmed = errors.New("mfa: factor already confirmed")

// ErrNotConfirmed is a sign-in code checked against a factor not yet confirmed.
var ErrNotConfirmed = errors.New("mfa: factor not confirmed")

// ErrRevoked is any use of a revoked factor.
var ErrRevoked = errors.New("mfa: factor revoked")

// ErrInvalidFactor is malformed input to a factory or a mutator.
var ErrInvalidFactor = errors.New("mfa: invalid factor")

// ErrSecretUnreadable is a factor whose sealed secret does not open: its key is not configured, or
// the ciphertext is not this factor's. Only a code check needs it; revocation never does.
var ErrSecretUnreadable = errors.New("mfa: the factor's secret does not open")

// ErrPendingFactorExists is returned when a person who already holds a pending factor is given another.
var ErrPendingFactorExists = errors.New("mfa: the person already holds a pending factor")
