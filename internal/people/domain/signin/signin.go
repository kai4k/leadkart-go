// Package signin is the log of when members signed in: written once from a session event, never changed.
package signin

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrInvalid says a sign-in lacks its session, company, member or time.
var ErrInvalid = errors.New("signin: session, company, member and time are required")

// Start is one session's start, as it arrives and as it is stored.
type Start struct {
	SessionID string
	TenantID  tenancy.ID
	Member    string
	At        time.Time
}

// SignIn is a logged sign-in.
type SignIn struct{ start Start }

// NewSignIn refuses a row the log could not be read back by.
func NewSignIn(s Start) (*SignIn, error) {
	if s.SessionID == "" || s.TenantID == "" || s.Member == "" || s.At.IsZero() {
		return nil, ErrInvalid
	}
	return &SignIn{start: s}, nil
}

// UnmarshalFromDB rehydrates a stored sign-in.
func UnmarshalFromDB(s Start) SignIn { return SignIn{start: s} }

// SessionID names the session.
func (s SignIn) SessionID() string { return s.start.SessionID }

// TenantID names the company signed into.
func (s SignIn) TenantID() tenancy.ID { return s.start.TenantID }

// Member is the membership that signed in.
func (s SignIn) Member() string { return s.start.Member }

// At is when the session started.
func (s SignIn) At() time.Time { return s.start.At }

// ListQuery is one page of a member's sign-ins, newest first; At lies in [From, Until).
type ListQuery struct {
	TenantID    tenancy.ID
	Member      string
	From, Until time.Time
	Cursor      pagination.Cursor
	PageSize    int
}

// Repository stores sign-ins.
//
// arch-test:append-only table=people.sign_ins — a sign-in that happened is never changed.
type Repository interface {
	// Add records a sign-in; a session already recorded is left as it is.
	Add(ctx context.Context, s *SignIn) error
	ListByMember(ctx context.Context, q ListQuery) (pagination.Page[SignIn], error)
	// FirstPerMember answers each member's first sign-in in [from, until).
	ListFirstPerMember(ctx context.Context, tenantID tenancy.ID, from, until time.Time) (map[string]time.Time, error)
}
