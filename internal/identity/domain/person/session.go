package person

import (
	"fmt"
	"time"
)

// SessionID names the person's one signed-in device: the id of the refresh-token
// family the last sign-in opened (refreshtoken.FamilyID, carried here as its string so
// this package does not import the family's). Every access token carries it as
// family_id; authn refuses a token whose session is not the person's current one.
type SessionID string

// IsZero reports whether no session is named.
func (s SessionID) IsZero() bool { return s == "" }

// String returns the underlying id.
func (s SessionID) String() string { return string(s) }

// SessionCompany is the company a session opens in: the tenant and the person's membership
// there (carried as strings, like [SessionID], so this package imports neither). Every sign-in
// names it (owner decision 4, 2026-12-08): the other companies that still have the person are
// told they signed in elsewhere, never which company.
type SessionCompany struct {
	TenantID     string
	MembershipID string
}

// CurrentSession returns the person's one current session (owner decision
// 2026-11-29: one person signs in on one device at a time). Zero when the person has
// never signed in.
func (p *Person) CurrentSession() SessionID { return p.currentSession }

// StartSession makes id the person's one session: the last sign-in wins, and every
// other session is over from this moment (the login revokes their refresh families in
// the same transaction, and authn refuses their access tokens with session_replaced).
// It records [SessionStartedEvent] naming the session it replaced, so the cached
// session guard is evicted, and the company it opens in. A person who may not sign in cannot
// start one.
func (p *Person) StartSession(id SessionID, in SessionCompany, now time.Time) error {
	if id.IsZero() {
		return fmt.Errorf("%w: session id required", ErrInvalid)
	}
	if in.TenantID == "" || in.MembershipID == "" {
		return fmt.Errorf("%w: a session opens in a company", ErrInvalid)
	}
	if !p.MaySignIn() {
		return fmt.Errorf("%w: a person who may not sign in cannot start a session", ErrInvalid)
	}
	previous := p.currentSession
	p.currentSession = id
	p.recordEvent(SessionStartedEvent{
		PersonID:          p.id,
		SessionID:         id,
		PreviousSessionID: previous,
		Company:           in,
		At:                now.UTC(),
	})
	return nil
}

// EndSession signs the person out of id when it is their current session (sign-out,
// revoking that device, signing out everywhere): the person is left with no session,
// so the cached session guard is evicted and the access tokens of id are refused on
// their very next request rather than at their expiry (review PSR-M3). It records
// [SessionEndedEvent] and reports true only when it ended the current session; any
// other id (zero, replaced, never current) changes nothing.
func (p *Person) EndSession(id SessionID, now time.Time) bool {
	if id.IsZero() || id != p.currentSession {
		return false
	}
	p.currentSession = ""
	p.recordEvent(SessionEndedEvent{PersonID: p.id, SessionID: id, At: now.UTC()})
	return true
}
