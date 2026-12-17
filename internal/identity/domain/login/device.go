package login

// DeviceDigest is the keyed digest of a known browser's device id (ADR 0079 amendment, the known
// browser): the only form in which a device id is ever stored or compared. The id itself rides in
// the device token and is never persisted.
type DeviceDigest [32]byte

// DeviceCountProvider is the failed-attempt counters of known browsers, one row per (login, browser)
// (OWASP device cookie). A browser that signed in as an email before counts its wrong passwords on
// its own rows and neither reads nor writes the login's own count or lock, so strangers who
// guess at an address lock strangers out, never the person's own browser.
//
// The company's admin reset clears a login's browsers' rows with the login's own count, in the
// transaction that writes the new password ([Login.PullDeviceReset]).
type DeviceCountProvider interface {
	// On is the counter of the browser d: [AttemptCounter] over its rows.
	On(d DeviceDigest) AttemptCounter
}
