package command

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
)

// ----- The known browser (ADR 0079 amendment, OWASP device cookie) -------------------------------
//
// A browser that signed in as an email before sends the device token it was given ([jwt.Issuer.IssueDeviceToken]).
// A valid one makes the attempt a known browser's: it counts its wrong passwords on its own rows
// ([login.DeviceCountProvider]) and neither reads nor writes the login's own count or lock, so a stranger who
// knows an address can lock strangers out, never this browser. Anything else (no token, a malformed,
// expired, foreign-email or badly signed one) is an unknown browser, answered the same, with no new
// error: the sign-in then runs exactly as it did. The token proves "signed in here before" and nothing
// more; the password, the second step and every permission check are never skipped.

// DeviceToken is the secret a browser holds to be known. It prints as [REDACTED] in every printer and
// encodes as such in a JSON log line, so a command or a result that carries one never leaks it; the
// ports read it with [DeviceToken.Reveal] only to put it on, or take it off, the wire.
type DeviceToken string

// String names the value, never the token.
func (DeviceToken) String() string { return "[REDACTED]" }

// GoString is [DeviceToken.String].
func (t DeviceToken) GoString() string { return t.String() }

// Format prints [DeviceToken.String] for every verb.
func (t DeviceToken) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, t.String()) }

// MarshalText is [DeviceToken.String].
func (t DeviceToken) MarshalText() ([]byte, error) { return []byte(t.String()), nil }

// Reveal is the token itself, for the HTTP boundary only.
func (t DeviceToken) Reveal() string { return string(t) }

// knownDevice is a browser a valid device token names for the address asked about.
type knownDevice struct {
	id     jwt.DeviceID
	digest login.DeviceDigest
}

// WithDeviceCounts returns the login with the known browsers' counters wired. Without them every
// attempt counts on the login's own rows (unit tests of the password path); production wiring always
// has them.
func (h LoginHandler) WithDeviceCounts(d login.DeviceCountProvider) LoginHandler {
	h.devices = d
	return h
}

// recognise is the known browser token proves for addr, nil for an unknown one. It is a few HMACs, no
// query: every kind of bad token costs what a good one does.
func (h LoginHandler) recognise(addr email.Address, token DeviceToken) *knownDevice {
	if h.devices == nil {
		return nil
	}
	id, ok := h.jwt.VerifyDeviceToken(addr, token.Reveal())
	if !ok {
		return nil
	}
	return &knownDevice{id: id, digest: h.jwt.DeviceDigest(id)}
}

// counterFor is what an attempt of the browser d counts on: its own rows, or the logins' when d is
// nil.
func (h LoginHandler) counterFor(d *knownDevice) login.AttemptCounter {
	if d == nil {
		return h.logins
	}
	return h.devices.On(d.digest)
}

// digestOf is d's digest for a token that must carry it (the second step's challenge), nil for none.
func (d *knownDevice) digestOf() *login.DeviceDigest {
	if d == nil {
		return nil
	}
	return &d.digest
}

// counterOfDigest is the counter a challenge's password step was counted on.
func (h LoginHandler) counterOfDigest(c jwt.MfaChallengeClaims) login.AttemptCounter {
	if d, ok := c.DeviceDigest(); ok && h.devices != nil {
		return h.devices.On(d)
	}
	return h.logins
}

// deviceGrant says a session step is a full sign-in that answers the browser's device token: the one the
// request sent (empty: none), validated against the person's address once the session opens.
type deviceGrant struct{ presented DeviceToken }

// issue is the device token a full sign-in answers for addr: the presented one renewed when it is valid
// for addr (the same device id), else one for a new browser.
func (o sessionOpener) issueDeviceToken(addr email.Address, g deviceGrant) (DeviceToken, error) {
	id, ok := o.jwt.VerifyDeviceToken(addr, g.presented.Reveal())
	if !ok {
		var err error
		if id, err = jwt.NewDeviceID(); err != nil {
			return "", fmt.Errorf("%s: %w", o.op, err)
		}
	}
	return DeviceToken(o.jwt.IssueDeviceToken(addr, id)), nil
}

// signedInCounter is what a signed-in session's code attempts count on: the known browser's rows when
// the request carries a token that proves one for the session's person, else the login's. The person
// is read only when a token was sent.
func (h LoginHandler) signedInCounter(ctx context.Context, s SignedInSession) (login.AttemptCounter, error) {
	if s.Device == "" || h.devices == nil {
		return h.logins, nil
	}
	p, err := h.persons.GetByID(ctx, s.PersonID)
	if err != nil {
		return nil, fmt.Errorf("mfa: read the person: %w", err)
	}
	return h.counterFor(h.recognise(p.Email(), s.Device)), nil
}
