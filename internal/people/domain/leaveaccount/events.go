package leaveaccount

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
)

// Fact is what every request event says.
type Fact struct {
	TenantID tenancy.ID
	ID       RequestID
	Member   string
	TypeID   leavetype.ID
	From, To time.Time
	HalfDays int
	Manager  string
	At       time.Time
}

func (a *Account) fact(r Request, now time.Time) Fact {
	return Fact{
		TenantID: a.s.TenantID, ID: r.ID, Member: a.s.Member, TypeID: r.TypeID, From: r.From, To: r.To,
		HalfDays: r.HalfDays, Manager: r.ManagerAtApply, At: now.UTC(),
	}
}

// Requested says leave was asked for.
type Requested struct{ Fact }

// RequestApproved says it was granted.
type RequestApproved struct{ Fact }

// RequestRejected says it was refused.
type RequestRejected struct {
	Fact
	Reason string
}

// RequestCancelled says it was withdrawn.
type RequestCancelled struct {
	Fact
	WasApproved bool
	Reason      string
}

// Adjusted says a balance was moved by hand.
type Adjusted struct {
	TenantID tenancy.ID
	Member   string
	TypeID   leavetype.ID
	Year     int
	HalfDays int
	Reason   string
	By       string
	At       time.Time
}

// Granted says the yearly quota or a carry forward was booked.
type Granted struct {
	TenantID tenancy.ID
	Member   string
	TypeID   leavetype.ID
	Year     int
	Kind     Kind
	HalfDays int
	At       time.Time
}
