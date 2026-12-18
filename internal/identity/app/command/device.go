package command

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
)

// ----- The known browser (ADR 0079 amendment, OWASP device cookie) -------------------------------
//
// A browser that signed in as an email before sends the device token it was given ([jwt.Issuer.IssueDeviceToken]).
// The token is a signed id and proves nothing by itself (review F7, C1): a browser is KNOWN on a login only
// where the server holds a trust row for it, written when a sign-in that proved that login's own, settled
// password opened a session, and only while the login's password is the one that row names. On such a login
// the attempt counts its wrong passwords on the browser's own rows ([login.DeviceCountProvider]) and neither
// reads nor writes the login's own count or lock, so a stranger who knows an address can lock strangers out,
// never this browser. Every other login of the attempt counts on the login, as for an unknown browser, so
// whoever can finish one sign-in for an address gets no guesses at the person's other logins outside their
// locks; and a password change, an admin reset or a temporary password ends the trust by itself. A missing,
// malformed, expired, foreign-email or badly signed token is an unknown browser, answered the same, with no
// new error. The token proves "signed in here before" and nothing more; the password, the second step and
// every permission check are never skipped.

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

// WithDeviceCounts returns the login with the known browsers' trust and counters wired. Without them every
// attempt counts on the login's own rows (unit tests of the password path); production wiring always
// has them.
func (h LoginHandler) WithDeviceCounts(d login.DeviceCountProvider) LoginHandler {
	h.devices = d
	return h
}

// recognise is the browser the token names for addr, nil for an unknown one. It is a few HMACs, no
// query: every kind of bad token costs what a good one does. That the browser is KNOWN on a login is the
// server's trust row ([LoginHandler.counterFor]), never the token.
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

// counterFor is what an attempt of the browser d counts on, over the logins whose current password
// epochs ([login.Login.PasswordSetAt]) are epochs: a login the browser is trusted on at that very epoch
// counts on the browser's own rows, every other login on the login's. d nil (an unknown browser), or
// trusted on none, is the logins' counter alone, as it always was. A known browser costs one more read
// (the trust), which only a valid token for this address reaches.
func (h LoginHandler) counterFor(ctx context.Context, d *knownDevice, epochs map[membership.ID]time.Time) (login.AttemptCounter, error) {
	if d == nil || len(epochs) == 0 {
		return h.logins, nil
	}
	trusted, err := h.devices.Trusted(ctx, d.digest, slices.Sorted(maps.Keys(epochs)), h.now())
	if err != nil {
		return nil, fmt.Errorf("login: read the browser's trust: %w", err)
	}
	on := make(map[membership.ID]bool, len(epochs))
	for id, epoch := range epochs {
		if at, ok := trusted[id]; ok && !epoch.IsZero() && at.Equal(epoch) {
			on[id] = true
		}
	}
	if len(on) == 0 {
		return h.logins, nil
	}
	return routedCounter{own: h.logins, device: h.devices.On(d.digest), onDevice: on}, nil
}

// epochsOf is the password epoch of each candidate's login.
func epochsOf(cs []signin.Candidate) map[membership.ID]time.Time {
	out := make(map[membership.ID]time.Time, len(cs))
	for _, c := range cs {
		out[c.Company.MembershipID] = c.PasswordSetAt
	}
	return out
}

// loginEpochs reads, in one query, the password epoch of each login of ids that p holds (no lock): the
// second step and the step-up know the person, not the candidates the sign-in resolved.
func (h LoginHandler) loginEpochs(ctx context.Context, p *person.Person, ids []membership.ID) (map[membership.ID]time.Time, error) {
	_, candidates, err := h.authRouter.ResolveByEmail(ctx, p.Email())
	if err != nil {
		return nil, fmt.Errorf("login: read the logins: %w", err)
	}
	out := make(map[membership.ID]time.Time, len(ids))
	for _, c := range candidates {
		if slices.Contains(ids, c.Company.MembershipID) {
			out[c.Company.MembershipID] = c.PasswordSetAt
		}
	}
	return out, nil
}

// routedCounter is the [login.AttemptCounter] of an attempt whose logins do not all count in one place: the
// logins the browser is trusted on count on its own rows, the others on the logins'.
type routedCounter struct {
	own, device login.AttemptCounter
	onDevice    map[membership.ID]bool
}

func (r routedCounter) of(id membership.ID) login.AttemptCounter {
	if r.onDevice[id] {
		return r.device
	}
	return r.own
}

// UpdateByIDsOnFailedLogins counts on each side its own logins, one statement per side.
func (r routedCounter) UpdateByIDsOnFailedLogins(ctx context.Context, ids []membership.ID, p login.LockoutPolicy, now time.Time) (map[membership.ID]person.LockoutOutcome, error) {
	var mine, theirs []membership.ID
	for _, id := range ids {
		if r.onDevice[id] {
			theirs = append(theirs, id)
		} else {
			mine = append(mine, id)
		}
	}
	out := make(map[membership.ID]person.LockoutOutcome, len(ids))
	for _, side := range []struct {
		c   login.AttemptCounter
		ids []membership.ID
	}{{r.own, mine}, {r.device, theirs}} {
		if len(side.ids) == 0 {
			continue
		}
		got, err := side.c.UpdateByIDsOnFailedLogins(ctx, side.ids, p, now)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, got)
	}
	return out, nil
}

// UpdateByIDOnSuccessfulLogin clears where the login counted.
func (r routedCounter) UpdateByIDOnSuccessfulLogin(ctx context.Context, id membership.ID, now, ownLock time.Time) (person.LockoutClear, error) {
	return r.of(id).UpdateByIDOnSuccessfulLogin(ctx, id, now, ownLock)
}

// UpdateByIDOnAcceptedElsewhere undoes where the login counted.
func (r routedCounter) UpdateByIDOnAcceptedElsewhere(ctx context.Context, id membership.ID, registered person.LockoutOutcome, at time.Time) error {
	return r.of(id).UpdateByIDOnAcceptedElsewhere(ctx, id, registered, at)
}

// AddLockEvents announces only the logins' own locks: a browser's lock is its own, announced to no one.
func (r routedCounter) AddLockEvents(ctx context.Context, outs map[membership.ID]person.LockoutOutcome, at time.Time) error {
	mine := make(map[membership.ID]person.LockoutOutcome, len(outs))
	for id, o := range outs {
		if !r.onDevice[id] {
			mine[id] = o
		}
	}
	if len(mine) == 0 {
		return nil
	}
	return r.own.AddLockEvents(ctx, mine, at)
}

// digestOf is d's digest for a token that must carry it (the second step's challenge), nil for none.
func (d *knownDevice) digestOf() *login.DeviceDigest {
	if d == nil {
		return nil
	}
	return &d.digest
}

// counterOfChallenge is the counter the second step of challenge c counts on: where the password step
// counted. A challenge of an unknown browser counts on the logins; one bound to a known browser needs the
// browser's token again (the second step's header), which must be the very browser the challenge was bound
// to ([jwt.Issuer.MfaChallengeDevice]); anything else spends the challenge's token no further
// ([ErrMfaChallengeExpired]).
func (h LoginHandler) counterOfChallenge(ctx context.Context, c jwt.MfaChallengeClaims, token DeviceToken, ids []membership.ID) (login.AttemptCounter, error) {
	if !c.HasDevice() || h.devices == nil {
		return h.logins, nil
	}
	p, err := h.persons.GetByID(ctx, person.ID(c.Subject))
	if err != nil {
		return nil, fmt.Errorf("mfa: read the person: %w", err)
	}
	d := h.recognise(p.Email(), token)
	if d == nil || !h.jwt.MfaChallengeDevice(c, d.digest) {
		return nil, ErrMfaChallengeExpired
	}
	epochs, err := h.loginEpochs(ctx, p, ids)
	if err != nil {
		return nil, err
	}
	return h.counterFor(ctx, d, epochs)
}

// deviceGrant says a session step is a full sign-in that answers the browser's device token: the one the
// request sent (empty: none), validated against the person's address once the session opens, and the logins
// whose password this sign-in proved: the browser is trusted on each whose password is the person's own and
// settled ([sessionOpener.trustBrowser]).
type deviceGrant struct {
	presented DeviceToken
	proven    []membership.ID
}

// trustBrowser is the device id a full sign-in answers for addr: the presented token's, renewed, when it
// is valid for addr, else a new browser's. In the session transaction it trusts the browser on each proven
// login whose password is the person's own and settled: never a temporary password (the member must change
// it), never a must-change login, never one set inside the lockout window ([login.PasswordSettled]: whoever
// controls a company's password could otherwise set it just before signing in). The trust is of the
// password epoch read now, under the share lock; a change of it ends the trust ([LoginHandler.counterFor]).
func (o sessionOpener) trustBrowser(ctx context.Context, addr email.Address, who person.ID, g deviceGrant, refused error) (jwt.DeviceID, error) {
	id, ok := o.jwt.VerifyDeviceToken(addr, g.presented.Reveal())
	if !ok {
		var err error
		if id, err = jwt.NewDeviceID(); err != nil {
			return jwt.DeviceID{}, fmt.Errorf("%s: %w", o.op, err)
		}
	}
	if o.devices == nil {
		return id, nil
	}
	now := o.now()
	var grants []login.TrustGrant
	for _, mid := range slices.Sorted(slices.Values(g.proven)) {
		l, err := o.recheckLogin(ctx, mid, refused)
		if err != nil {
			return jwt.DeviceID{}, err
		}
		if l.PersonID() != who || l.MustChangePassword() || !login.PasswordSettled(l.PasswordSetAt(), now) {
			continue
		}
		grants = append(grants, login.TrustGrant{Login: mid, PasswordSetAt: l.PasswordSetAt()})
	}
	if err := o.devices.Trust(ctx, o.jwt.DeviceDigest(id), grants, now); err != nil {
		return jwt.DeviceID{}, fmt.Errorf("%s: trust the browser: %w", o.op, err)
	}
	return id, nil
}

// issueDeviceToken is the device token of browser id for addr.
func (o sessionOpener) issueDeviceToken(addr email.Address, id jwt.DeviceID) DeviceToken {
	return DeviceToken(o.jwt.IssueDeviceToken(addr, id))
}

// signedInCounter is what a signed-in session's code attempts count on: the known browser's rows when
// the request carries a token that proves one for the session's person and the browser is trusted on the
// session's login, else the login's. The person is read only when a token was sent.
func (h LoginHandler) signedInCounter(ctx context.Context, s SignedInSession) (login.AttemptCounter, error) {
	if s.Device == "" || h.devices == nil {
		return h.logins, nil
	}
	p, err := h.persons.GetByID(ctx, s.PersonID)
	if err != nil {
		return nil, fmt.Errorf("mfa: read the person: %w", err)
	}
	d := h.recognise(p.Email(), s.Device)
	if d == nil {
		return h.logins, nil
	}
	epochs, err := h.loginEpochs(ctx, p, []membership.ID{s.LoginID})
	if err != nil {
		return nil, err
	}
	return h.counterFor(ctx, d, epochs)
}

// provenIDs are the memberships of the logins a password matched.
func provenIDs(cs []signin.Candidate) []membership.ID {
	out := make([]membership.ID, len(cs))
	for i, c := range cs {
		out[i] = c.Company.MembershipID
	}
	return out
}

// membershipIDsOf is the memberships a token names (its claims carry them as text).
func membershipIDsOf(ids []string) []membership.ID {
	out := make([]membership.ID, len(ids))
	for i, id := range ids {
		out[i] = membership.ID(id)
	}
	return out
}
