package person

import (
	"fmt"
	"maps"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// SessionID names one signed-in device: the id of the refresh-token family a sign-in
// opened (refreshtoken.FamilyID, carried here as its string so this package does not
// import the family's). Every access token carries it as family_id; authn refuses a
// token whose session is not the current one of its company.
type SessionID string

// IsZero reports whether no session is named.
func (s SessionID) IsZero() bool { return s == "" }

// String returns the underlying id.
func (s SessionID) String() string { return string(s) }

// SessionCompany is the company a session opens in: the tenant and the person's membership
// there (carried as strings, like [SessionID], so this package imports neither).
type SessionCompany struct {
	TenantID     string
	MembershipID string
}

// SessionIn returns the person's current session in the company tenantID: one device per
// login (ADR 0079 amendment, fix round 1, I1; a login is a membership, one per company).
// Zero when they have none there.
func (p *Person) SessionIn(tenantID tenant.ID) SessionID { return p.sessions[tenantID.String()] }

// Sessions returns a copy of the current session of each company, keyed by tenant id.
func (p *Person) Sessions() map[string]SessionID { return copySessions(p.sessions) }

// HoldsSession reports whether id is the current session of one of the person's companies.
func (p *Person) HoldsSession(id SessionID) bool {
	if id.IsZero() {
		return false
	}
	for _, s := range p.sessions {
		if s == id {
			return true
		}
	}
	return false
}

// StartSession makes id the person's session in the company in: the last sign-in to that
// company wins, and its previous session there is over from this moment (the session step
// revokes its refresh family in the same transaction, and authn refuses its access tokens with
// session_replaced). Sessions in the person's other companies are untouched (one device per
// login). It records [SessionStartedEvent] naming the session it replaced there, so the cached
// session guard is evicted. A person who may not sign in cannot start one.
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
	previous := p.sessions[in.TenantID]
	if p.sessions == nil {
		p.sessions = make(map[string]SessionID)
	}
	p.sessions[in.TenantID] = id
	p.recordEvent(SessionStartedEvent{
		PersonID:          p.id,
		SessionID:         id,
		PreviousSessionID: previous,
		Company:           in,
		At:                now.UTC(),
	})
	return nil
}

// EndSession signs the person out of id when it is the current session of one of their
// companies (sign-out, revoking that device, signing out everywhere, a switch away): that
// company is left with no session, so the cached session guard is evicted and the access
// tokens of id are refused on their very next request rather than at their expiry (review
// PSR-M3). It records [SessionEndedEvent] and reports true only when it ended a current
// session; any other id (zero, replaced, never current) changes nothing.
func (p *Person) EndSession(id SessionID, now time.Time) bool {
	if id.IsZero() {
		return false
	}
	for tenantID, s := range p.sessions {
		if s == id {
			delete(p.sessions, tenantID)
			p.recordEvent(SessionEndedEvent{PersonID: p.id, SessionID: id, At: now.UTC()})
			return true
		}
	}
	return false
}

// EndSessionIn ends the person's current session in the company tenantID, if any (their
// membership there moved to another person: an email change). Reports whether it ended one.
func (p *Person) EndSessionIn(tenantID tenant.ID, now time.Time) bool {
	return p.EndSession(p.sessions[tenantID.String()], now)
}

func copySessions(in map[string]SessionID) map[string]SessionID {
	out := make(map[string]SessionID, len(in))
	maps.Copy(out, in)
	return out
}
