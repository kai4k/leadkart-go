// Package depositslip is a bank deposit slip (DS-0001): the in-hand cheques paid into one company bank
// account on one day (design cheque-deposits-design.md). A slip is a draft while cheques are added and
// removed, then deposited: every cheque on it goes to the bank on that day. A cheque is on at most one
// open slip. Nothing is deleted.
package depositslip

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid is the sentinel for a refused value. Map to HTTP 422.
var ErrInvalid = errors.New("deposit slip: invalid")

// ErrNotFound is the answer for no slip with that id in the caller's company. Map to HTTP 404.
var ErrNotFound = errors.New("deposit slip: not found")

// ErrNotDraft is returned when a deposited slip is changed or deposited again. Map to 409.
var ErrNotDraft = errors.New("deposit slip: already deposited")

// ErrChequeOnOpenSlip is returned when a cheque is already on another open slip. Map to 409.
var ErrChequeOnOpenSlip = errors.New("deposit slip: a cheque is already on an open slip")

// ID is a UUIDv7.
type ID string

// String returns the UUID text.
func (id ID) String() string { return string(id) }

// State is where a slip stands.
type State string

// The closed set.
const (
	StateDraft     State = "draft"
	StateDeposited State = "deposited"
)

// Line is one cheque on a slip, with the amount it had when it was added.
type Line struct {
	ChequeID    string
	AmountPaise int64
}

// Slip is the aggregate root.
type Slip struct {
	id            ID
	tenantID      tenant.ID
	numberSeq     int64
	bankAccountID string
	bankLabel     string
	state         State
	depositOn     *time.Time
	lines         []Line
	createdBy     membership.ID
	createdAt     time.Time
	updatedAt     time.Time
}

// NewInput is the [NewSlip] input.
type NewInput struct {
	ID            ID
	TenantID      tenant.ID
	NumberSeq     int64
	BankAccountID string
	BankLabel     string
	CreatedBy     membership.ID
	Now           time.Time
}

// NewSlip creates a draft slip; the caller gives it its cheques with [Slip.ReplaceCheques] before it
// is stored (a slip holds at least one).
func NewSlip(in NewInput) (*Slip, error) {
	switch {
	case in.ID == "" || in.TenantID == "" || in.BankAccountID == "" || in.CreatedBy == "" || in.Now.IsZero():
		return nil, fmt.Errorf("%w: id, tenant, bank account, creator and time required", ErrInvalid)
	case in.NumberSeq <= 0:
		return nil, fmt.Errorf("%w: number required", ErrInvalid)
	case strings.TrimSpace(in.BankLabel) == "":
		return nil, fmt.Errorf("%w: bank account label required", ErrInvalid)
	}
	return &Slip{
		id: in.ID, tenantID: in.TenantID, numberSeq: in.NumberSeq, bankAccountID: in.BankAccountID, bankLabel: in.BankLabel,
		state: StateDraft, createdBy: in.CreatedBy, createdAt: in.Now, updatedAt: in.Now,
	}, nil
}

// Snapshot is the stored shape of a slip, for [UnmarshalFromDB].
type Snapshot struct {
	ID            ID
	TenantID      tenant.ID
	NumberSeq     int64
	BankAccountID string
	BankLabel     string
	State         State
	DepositOn     *time.Time
	Lines         []Line
	CreatedBy     membership.ID
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// UnmarshalFromDB rehydrates a stored slip; it does not validate.
func UnmarshalFromDB(s Snapshot) *Slip {
	return &Slip{
		id: s.ID, tenantID: s.TenantID, numberSeq: s.NumberSeq, bankAccountID: s.BankAccountID, bankLabel: s.BankLabel,
		state: s.State, depositOn: s.DepositOn, lines: slices.Clone(s.Lines), createdBy: s.CreatedBy, createdAt: s.CreatedAt, updatedAt: s.UpdatedAt,
	}
}

// ReplaceCheques replaces the cheques on a draft slip. Each cheque appears once, and a slip holds at
// least one (an empty draft would use up a DS number and could never be deposited).
func (s *Slip) ReplaceCheques(lines []Line, now time.Time) error {
	if s.state != StateDraft {
		return ErrNotDraft
	}
	if len(lines) == 0 {
		return fmt.Errorf("%w: a slip needs at least one cheque", ErrInvalid)
	}
	seen := make(map[string]bool, len(lines))
	for _, l := range lines {
		switch {
		case l.ChequeID == "" || l.AmountPaise <= 0:
			return fmt.Errorf("%w: every cheque needs an id and an amount", ErrInvalid)
		case seen[l.ChequeID]:
			return fmt.Errorf("%w: a cheque is on the slip twice", ErrInvalid)
		}
		seen[l.ChequeID] = true
	}
	s.lines, s.updatedAt = slices.Clone(lines), now
	return nil
}

// Deposit puts the slip to the bank on day on (the business date): the caller deposits every cheque on it.
func (s *Slip) Deposit(on, now time.Time) error {
	if s.state != StateDraft {
		return ErrNotDraft
	}
	if len(s.lines) == 0 {
		return fmt.Errorf("%w: a slip with no cheques cannot be deposited", ErrInvalid)
	}
	s.state, s.depositOn, s.updatedAt = StateDeposited, &on, now
	return nil
}

// ID is the slip id.
func (s *Slip) ID() ID { return s.id }

// TenantID is the company.
func (s *Slip) TenantID() tenant.ID { return s.tenantID }

// NumberSeq is the slip's place in the company's deposit-slip sequence (DS-0007 is 7).
func (s *Slip) NumberSeq() int64 { return s.numberSeq }

// BankAccountID is the company bank account the slip is paid into.
func (s *Slip) BankAccountID() string { return s.bankAccountID }

// BankLabel is what the slip prints for the account, as it was when the slip was made.
func (s *Slip) BankLabel() string { return s.bankLabel }

// State is draft or deposited.
func (s *Slip) State() State { return s.state }

// DepositOn is the day it went to the bank, nil for a draft.
func (s *Slip) DepositOn() *time.Time { return s.depositOn }

// Lines returns a copy of the cheques on the slip.
func (s *Slip) Lines() []Line { return slices.Clone(s.lines) }

// TotalPaise is what the slip adds up to.
func (s *Slip) TotalPaise() int64 {
	var sum int64
	for _, l := range s.lines {
		sum += l.AmountPaise
	}
	return sum
}

// CreatedBy is the member who made it.
func (s *Slip) CreatedBy() membership.ID { return s.createdBy }

// CreatedAt is when it was made.
func (s *Slip) CreatedAt() time.Time { return s.createdAt }

// UpdatedAt is when it last changed.
func (s *Slip) UpdatedAt() time.Time { return s.updatedAt }

// Repository persists slips. It owns the transaction unless the caller's unit of work is open on ctx.
type Repository interface {
	// Add stores a new slip with its cheques; [ErrChequeOnOpenSlip] when one of them is on another draft.
	Add(ctx context.Context, s *Slip) error
	// GetByID returns the slip or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Slip, error)
	// UpdateByID loads the slip under a row lock, runs fn and persists when fn answers (true, nil).
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, fn func(*Slip) (bool, error)) error
}
