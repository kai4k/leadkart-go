package login

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// DeviceDigest is the keyed digest of a known browser's device id (ADR 0079 amendment, the known
// browser): the only form in which a device id is ever stored or compared. The id itself rides in
// the device token and is never persisted.
type DeviceDigest [32]byte

// TrustGrant is one login a browser is trusted on: the password epoch ([Login.PasswordSetAt]) it was
// trusted at.
type TrustGrant struct {
	Login         membership.ID
	PasswordSetAt time.Time
}

// DeviceCountProvider is what a known browser is, on the server (OWASP device cookie): the logins it
// is trusted on, and the failed-password counters it keeps on them, one row per (login, browser).
//
// A browser is trusted on a login when a sign-in that proved that login's own, settled password
// opened a session ([Trust]); the trust is of the password it proved ([TrustGrant.PasswordSetAt]), so
// a password change, an admin reset or a temporary password ends it with no clean-up. Only a login a
// browser is trusted on counts its wrong passwords on the browser's own rows and neither reads nor
// writes the login's own count or lock; every other login of the attempt counts on the login, as for
// an unknown browser. A token alone therefore proves nothing about any login: whoever can finish one
// sign-in for an address gets no more guesses at the person's other logins.
//
// The company's admin reset clears a login's browsers' rows with the login's own count, in the
// transaction that writes the new password ([Login.PullDeviceReset]).
type DeviceCountProvider interface {
	// On is the counter of the browser d: [AttemptCounter] over its rows.
	On(d DeviceDigest) AttemptCounter

	// Trusted answers, for each of ids the browser d is trusted on, the password epoch it was
	// trusted at; a login it is not trusted on is absent, and so is one whose trust was last renewed more than
	// [DeviceTrustTTL] before now (the answer never depends on the purge job having run). A plain read.
	Trusted(ctx context.Context, d DeviceDigest, ids []membership.ID, now time.Time) (map[membership.ID]time.Time, error)

	// Trust records the browser d as trusted on each login of grants at now, in the caller's
	// transaction (the session step's), renewing a trust it already has. A login with no row is
	// skipped.
	Trust(ctx context.Context, d DeviceDigest, grants []TrustGrant, now time.Time) error
}

// DeviceTrustTTL is how long a trust row counts after its last renewal: the device token's own lifetime.
// The read ignores an older row ([DeviceCountProvider.Trusted]); the purge job only reclaims it.
const DeviceTrustTTL = 180 * 24 * time.Hour
