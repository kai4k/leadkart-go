// Package leaveaccount is one member's leave year: what was granted and what was asked for. It is
// the unit that never lets a balance be overdrawn.
package leaveaccount

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// ID identifies an account.
type ID string

// RequestID identifies one leave request.
type RequestID string

// EntryID identifies one balance entry.
type EntryID string

// Half says which half of an end date the leave takes.
type Half string

// The halves: a from date is full or second_half, a to date full or first_half.
const (
	Full       Half = "full"
	FirstHalf  Half = "first_half"
	SecondHalf Half = "second_half"
)

// State is where a request stands.
type State string

// String is the stored form.
func (s State) String() string { return string(s) }

// The states of a request.
const (
	Pending   State = "pending"
	Approved  State = "approved"
	Rejected  State = "rejected"
	Cancelled State = "cancelled"
)

// Kind is why an entry moved a balance.
type Kind string

// The kinds of an entry.
const (
	Grant        Kind = "grant"
	CarryForward Kind = "carry_forward"
	Adjustment   Kind = "adjustment"
	// CarryOut takes off a year what its next year's CarryForward brought over.
	CarryOut Kind = "carry_out"
)

const (
	maxReason     = 500
	maxAdjustment = 730
)

// ErrTypeInactive is the refusal that names a missing or inactive type.
var ErrTypeInactive = errors.New("leave: type is inactive")

// Refusals of a leave change.
var (
	ErrHalfDayNotAllowed   = errors.New("leave: type allows no half days")
	ErrHalf                = errors.New("leave: from_half is full or second_half, to_half full or first_half")
	ErrDates               = errors.New("leave: to is before from")
	ErrCrossesLeaveYear    = errors.New("leave: dates fall in two leave years")
	ErrNoWorkingDays       = errors.New("leave: no working day in the dates")
	ErrOverlaps            = errors.New("leave: overlaps a pending or approved request")
	ErrInsufficientBalance = errors.New("leave: balance too low")
	ErrReason              = errors.New("leave: reason too long or missing")
	ErrHalfDays            = errors.New("leave: half days must be -730 to 730 and not zero")
	ErrNotPending          = errors.New("leave: request is not pending")
	ErrLeaveStarted        = errors.New("leave: already started")
	ErrRequestNotFound     = errors.New("leave: request not found")
	ErrSelfDecision        = errors.New("leave: nobody decides their own request")
	ErrIdentity            = errors.New("leave: tenant id and member required")
)

// Span is the asked dates.
type Span struct {
	From, To         time.Time // calendar dates (UTC midnight)
	FromHalf, ToHalf Half
}

// Count answers the leave year and the working half days of s under the company's calendar.
func Count(cal workdaypolicy.Calendar, s Span) (year, halfDays int, err error) {
	switch {
	case s.FromHalf != Full && s.FromHalf != SecondHalf || s.ToHalf != Full && s.ToHalf != FirstHalf:
		return 0, 0, ErrHalf
	case s.To.Before(s.From):
		return 0, 0, ErrDates
	}
	year = cal.Policy.LeaveYear(s.From)
	if cal.Policy.LeaveYear(s.To) != year {
		return 0, 0, ErrCrossesLeaveYear
	}
	return year, cal.LeaveHalfDays(s.From, s.To, s.FromHalf == SecondHalf, s.ToHalf == FirstHalf), nil
}

// slots numbers the half days of s, so a morning and an afternoon of one date do not overlap.
func (s Span) slots() (first, last int64) {
	first, last = s.From.Unix()/86400*2, s.To.Unix()/86400*2+1
	if s.FromHalf == SecondHalf {
		first++
	}
	if s.ToHalf == FirstHalf {
		last--
	}
	return first, last
}

// Request is one application.
type Request struct {
	ID     RequestID
	TypeID leavetype.ID
	Span
	// HalfDays was counted at apply; a later holiday does not move it.
	HalfDays       int
	Reason         string
	State          State
	AppliedAt      time.Time
	ManagerAtApply string
	DecidedBy      string
	DecidedAt      time.Time
	DecisionReason string
	CancelledBy    string
	CancelledAt    time.Time
	CancelReason   string
}

// Entry is one append-only balance movement, in signed half days.
type Entry struct {
	ID       EntryID
	TypeID   leavetype.ID
	Kind     Kind
	HalfDays int
	Reason   string
	By       string // empty for a grant
	At       time.Time
}

// Balance is one type's standing. Available is not reduced by pending requests.
type Balance struct {
	TypeID             leavetype.ID
	GrantedHalfDays    int
	CarriedHalfDays    int
	CarriedOutHalfDays int
	AdjustedHalfDays   int
	TakenHalfDays      int
	PendingHalfDays    int
	AvailableHalfDays  int
}

// Snapshot is the stored form.
type Snapshot struct {
	ID       ID
	TenantID tenancy.ID
	Member   string
	Year     int
	Entries  []Entry
	Requests []Request
}

// Account is the aggregate.
type Account struct {
	s      Snapshot
	events []any
}

// New opens an empty account.
func New(id ID, tenantID tenancy.ID, member string, year int) (*Account, error) {
	if tenantID == "" || member == "" {
		return nil, ErrIdentity
	}
	return &Account{s: Snapshot{ID: id, TenantID: tenantID, Member: member, Year: year}}, nil
}

// UnmarshalFromDB rehydrates without validating.
func UnmarshalFromDB(s Snapshot) *Account { return &Account{s: s} }

// Snapshot returns a copy of the account's state.
func (a *Account) Snapshot() Snapshot {
	s := a.s
	s.Entries, s.Requests = slices.Clone(s.Entries), slices.Clone(s.Requests)
	return s
}

// PullEvents drains the recorded events.
func (a *Account) PullEvents() []any {
	out := a.events
	a.events = nil
	return out
}

func (a *Account) recordEvent(e any) { a.events = append(a.events, e) }

// Balance answers one type's standing.
func (a *Account) Balance(typeID leavetype.ID) Balance {
	b := Balance{TypeID: typeID}
	for _, e := range a.s.Entries {
		if e.TypeID != typeID {
			continue
		}
		switch e.Kind {
		case Grant:
			b.GrantedHalfDays += e.HalfDays
		case CarryForward:
			b.CarriedHalfDays += e.HalfDays
		case Adjustment:
			b.AdjustedHalfDays += e.HalfDays
		case CarryOut:
			b.CarriedOutHalfDays += e.HalfDays
		}
	}
	for _, r := range a.s.Requests {
		if r.TypeID != typeID {
			continue
		}
		switch r.State {
		case Approved:
			b.TakenHalfDays += r.HalfDays
		case Pending:
			b.PendingHalfDays += r.HalfDays
		case Rejected, Cancelled:
		}
	}
	b.AvailableHalfDays = b.GrantedHalfDays + b.CarriedHalfDays + b.AdjustedHalfDays - b.CarriedOutHalfDays - b.TakenHalfDays
	return b
}

// Application is what Apply needs besides the account.
type Application struct {
	ID       RequestID
	Span     Span
	HalfDays int // from [Count]
	Reason   string
	Manager  string
}

// Apply files a pending request.
func (a *Account) Apply(in Application, t leavetype.Snapshot, now time.Time) error {
	reason, err := optionalReason(in.Reason)
	if err != nil {
		return err
	}
	if err := a.admit(in, t); err != nil {
		return err
	}
	a.s.Requests = append(a.s.Requests, Request{
		ID: in.ID, TypeID: t.ID, Span: in.Span, HalfDays: in.HalfDays, Reason: reason,
		State: Pending, AppliedAt: now.UTC(), ManagerAtApply: in.Manager,
	})
	a.recordEvent(Requested{a.fact(a.s.Requests[len(a.s.Requests)-1], now)})
	return nil
}

func (a *Account) admit(in Application, t leavetype.Snapshot) error {
	switch {
	case !t.Active:
		return ErrTypeInactive
	case !t.HalfDayAllowed && (in.Span.FromHalf != Full || in.Span.ToHalf != Full):
		return ErrHalfDayNotAllowed
	case in.HalfDays <= 0:
		return ErrNoWorkingDays
	}
	first, last := in.Span.slots()
	for _, r := range a.s.Requests {
		if r.State != Pending && r.State != Approved {
			continue
		}
		if f, l := r.slots(); f <= last && first <= l {
			return ErrOverlaps
		}
	}
	b := a.Balance(t.ID)
	if !t.Unlimited && b.AvailableHalfDays-b.PendingHalfDays-in.HalfDays < 0 {
		return ErrInsufficientBalance
	}
	return nil
}

// Approve takes the days; the balance is checked again against what is already approved.
func (a *Account) Approve(id RequestID, t leavetype.Snapshot, by string, now time.Time) error {
	r, err := a.decidable(id, by)
	if err != nil {
		return err
	}
	if !t.Unlimited && a.Balance(r.TypeID).AvailableHalfDays < r.HalfDays {
		return ErrInsufficientBalance
	}
	r.State, r.DecidedBy, r.DecidedAt = Approved, by, now.UTC()
	a.recordEvent(RequestApproved{a.fact(*r, now)})
	return nil
}

// Reject closes a pending request with its reason.
func (a *Account) Reject(id RequestID, by, reason string, now time.Time) error {
	reason, err := requiredReason(reason)
	if err != nil {
		return err
	}
	r, err := a.decidable(id, by)
	if err != nil {
		return err
	}
	r.State, r.DecidedBy, r.DecidedAt, r.DecisionReason = Rejected, by, now.UTC(), reason
	a.recordEvent(RequestRejected{Fact: a.fact(*r, now), Reason: reason})
	return nil
}

func (a *Account) decidable(id RequestID, by string) (*Request, error) {
	r := a.request(id)
	switch {
	case r == nil:
		return nil, ErrRequestNotFound
	case by == a.s.Member:
		return nil, ErrSelfDecision
	case r.State != Pending:
		return nil, ErrNotPending
	}
	return r, nil
}

// Canceller is who cancels: the requester, or a member holding the approve reach over them.
type Canceller struct {
	By       string
	Approver bool
	Reason   string
	Today    time.Time // the company business day
}

// Cancel withdraws a pending request (the requester) or an approved one: the requester before it
// starts, an approver at any time with a reason.
func (a *Account) Cancel(id RequestID, c Canceller, now time.Time) error {
	reason, err := optionalReason(c.Reason)
	if err != nil {
		return err
	}
	r := a.request(id)
	if r == nil {
		return ErrRequestNotFound
	}
	was := r.State
	if err := a.mayCancel(*r, c, reason); err != nil {
		return err
	}
	r.State, r.CancelledBy, r.CancelledAt, r.CancelReason = Cancelled, c.By, now.UTC(), reason
	a.recordEvent(RequestCancelled{Fact: a.fact(*r, now), WasApproved: was == Approved, Reason: reason})
	return nil
}

func (a *Account) mayCancel(r Request, c Canceller, reason string) error {
	own := c.By == a.s.Member
	switch {
	case r.State == Pending && own:
		return nil
	case r.State != Approved:
		return ErrNotPending
	case own && r.From.After(c.Today):
		return nil
	case own || !c.Approver:
		return ErrLeaveStarted
	case reason == "":
		return ErrReason
	}
	return nil
}

func (a *Account) request(id RequestID) *Request {
	for i := range a.s.Requests {
		if a.s.Requests[i].ID == id {
			return &a.s.Requests[i]
		}
	}
	return nil
}

// Adjust moves a balance by hand, with its reason.
func (a *Account) Adjust(id EntryID, typeID leavetype.ID, halfDays int, reason, by string, now time.Time) error {
	if by == a.s.Member {
		return ErrSelfDecision
	}
	reason, err := requiredReason(reason)
	if err != nil {
		return err
	}
	if halfDays == 0 || halfDays < -maxAdjustment || halfDays > maxAdjustment {
		return ErrHalfDays
	}
	a.s.Entries = append(a.s.Entries, Entry{
		ID: id, TypeID: typeID, Kind: Adjustment, HalfDays: halfDays, Reason: reason, By: by, At: now.UTC(),
	})
	a.recordEvent(Adjusted{
		TenantID: a.s.TenantID, Member: a.s.Member, TypeID: typeID, Year: a.s.Year,
		HalfDays: halfDays, Reason: reason, By: by, At: now.UTC(),
	})
	return nil
}

// Credit books a yearly grant, carry forward or carry out, once per type and kind; it reports whether it did.
func (a *Account) Credit(id EntryID, typeID leavetype.ID, kind Kind, halfDays int, now time.Time) bool {
	if halfDays <= 0 || kind == Adjustment || slices.ContainsFunc(a.s.Entries, func(e Entry) bool {
		return e.TypeID == typeID && e.Kind == kind
	}) {
		return false
	}
	a.s.Entries = append(a.s.Entries, Entry{ID: id, TypeID: typeID, Kind: kind, HalfDays: halfDays, At: now.UTC()})
	moved := halfDays
	if kind == CarryOut {
		moved = -halfDays
	}
	a.recordEvent(Granted{
		TenantID: a.s.TenantID, Member: a.s.Member, TypeID: typeID, Year: a.s.Year,
		Kind: kind, HalfDays: moved, At: now.UTC(),
	})
	return true
}

// ProRataHalfDays is the grant of a member added on registeredOn: the whole quota when on or before
// the year start, else quota × remaining months / 12, the registration month counting up to its 15th.
func ProRataHalfDays(quota int, yearStart, registeredOn time.Time) int {
	if !registeredOn.After(yearStart) {
		return quota
	}
	passed := (registeredOn.Year()-yearStart.Year())*12 + int(registeredOn.Month()-yearStart.Month())
	if registeredOn.Day() > 15 {
		passed++
	}
	return quota * max(0, 12-passed) / 12
}

func optionalReason(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if utf8.RuneCountInString(v) > maxReason {
		return "", ErrReason
	}
	return v, nil
}

func requiredReason(raw string) (string, error) {
	v, err := optionalReason(raw)
	if err == nil && v == "" {
		err = ErrReason
	}
	return v, err
}

// Repository stores one account per member and leave year.
type Repository interface {
	// UpdateByKeys opens the account under newID when it is missing, locks it and hands it to fn.
	UpdateByKeys(ctx context.Context, tenantID tenancy.ID, member string, year int, newID ID, fn func(*Account) (bool, error)) error
	// UpdateByID locks a stored account and hands it to fn; [ErrRequestNotFound] when none.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Account) (bool, error)) error
	// GetByKeys answers the account, or an empty unstored one under newID.
	GetByKeys(ctx context.Context, tenantID tenancy.ID, member string, year int, newID ID) (*Account, error)
	// GetRequestKeys answers the account that holds the request, its member and year; [ErrRequestNotFound].
	GetRequestKeys(ctx context.Context, tenantID tenancy.ID, id RequestID) (account ID, member string, year int, err error)
}
