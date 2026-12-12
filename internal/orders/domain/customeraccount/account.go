// Package customeraccount is the credit account of one customer lead: the terms, the limit and
// the hold the company agreed with it, and the credit gate that reads them (design
// invoice-due-dates-design.md). Pure rules, no infrastructure.
//
// NULL terms or limit mean the company default; no stored row means every default ([NewAccount]).
// A limit of 0 (account or company default) means no limit.
package customeraccount

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid is the sentinel for a refused account change. Map to HTTP 422.
var ErrInvalid = errors.New("customer account: invalid")

// ErrVersionConflict is returned when the caller's expected version is not the stored one. Map to 409.
var ErrVersionConflict = errors.New("customer account: version conflict")

// MaxReasonChars bounds a change reason and a hold reason (the columns' CHECKs).
const MaxReasonChars = 300

// Hold is the manual hold mode (the NetSuite model): auto applies the rules, on always holds, off never holds.
type Hold string

// The closed set.
const (
	HoldAuto Hold = "auto"
	HoldOn   Hold = "on"
	HoldOff  Hold = "off"
)

// IsValid reports whether h is a known mode.
func (h Hold) IsValid() bool { return h == HoldAuto || h == HoldOn || h == HoldOff }

// Account is one customer's credit account.
type Account struct {
	tenantID   tenant.ID
	leadID     string
	termsDays  *int
	limitPaise *int64
	hold       Hold
	holdReason string
	version    int64
	updatedBy  membership.ID
	updatedAt  time.Time
	changes    []Change
}

// Change is one applied change, for the append-only history.
type Change struct {
	Version    int64
	TermsDays  *int
	LimitPaise *int64
	Hold       Hold
	HoldReason string
	Reason     string
	By         membership.ID
	// Operator is the LeadKart staff person who made the change inside operator scope (an import, ADR
	// 0080 precedent, preflight H1): By is then empty. Exactly one of the two is set.
	Operator uuid.UUID
	At       time.Time
}

// ErrNotFound is the repository's internal "no stored row" answer; a read turns it into the
// all-defaults account from [NewAccount].
var ErrNotFound = errors.New("customer account: not found")

// ImportedReason is the history reason of an account a workbook import created ([NewImported]).
const ImportedReason = "Imported"

// NewImported is the account a workbook import created for a new customer lead: the terms and limit
// the file gave (at least one), hold auto, version 1, with one history change ([ImportedReason]). Its
// author is exactly one of createdBy and operator, the LeadKart staff person importing inside operator
// scope ([completeness.CheckAuthor], preflight H1). Terms are 0 to 365 days and the limit is not
// negative, as for [Account.Change]. Stored with [Repository.AddMany].
func NewImported(tenantID tenant.ID, leadID string, termsDays *int, limitPaise *int64, createdBy membership.ID, operator uuid.UUID, now time.Time) (*Account, error) {
	switch {
	case tenantID == "" || leadID == "":
		return nil, fmt.Errorf("%w: tenant and customer lead id required", ErrInvalid)
	case termsDays == nil && limitPaise == nil:
		return nil, fmt.Errorf("%w: an imported account sets the terms or the limit", ErrInvalid)
	case termsDays != nil && (*termsDays < 0 || *termsDays > 365):
		return nil, fmt.Errorf("%w: terms are 0 to 365 days", ErrInvalid)
	case limitPaise != nil && *limitPaise < 0:
		return nil, fmt.Errorf("%w: the limit may not be negative", ErrInvalid)
	case now.IsZero():
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	if err := completeness.CheckAuthor(createdBy.String(), operator); err != nil {
		return nil, fmt.Errorf("customer account: %w", err)
	}
	return &Account{
		tenantID: tenantID, leadID: leadID, termsDays: termsDays, limitPaise: limitPaise, hold: HoldAuto,
		version: 1, updatedBy: createdBy, updatedAt: now,
		changes: []Change{{Version: 1, TermsDays: termsDays, LimitPaise: limitPaise, Hold: HoldAuto,
			Reason: ImportedReason, By: createdBy, Operator: operator, At: now}},
	}, nil
}

// NewAccount is the account of a customer nobody set anything for: all defaults, version 0. It is
// not stored until [Account.Change] is persisted.
func NewAccount(tenantID tenant.ID, leadID string) (*Account, error) {
	if tenantID == "" || leadID == "" {
		return nil, fmt.Errorf("%w: tenant and customer lead id required", ErrInvalid)
	}
	return &Account{tenantID: tenantID, leadID: leadID, hold: HoldAuto}, nil
}

// Snapshot is the stored shape of an account, for [UnmarshalFromDB].
type Snapshot struct {
	TenantID   tenant.ID
	LeadID     string
	TermsDays  *int
	LimitPaise *int64
	Hold       Hold
	HoldReason string
	Version    int64
	UpdatedBy  membership.ID
	UpdatedAt  time.Time
}

// UnmarshalFromDB rehydrates a stored account; it does not validate or emit.
func UnmarshalFromDB(s Snapshot) *Account {
	return &Account{
		tenantID: s.TenantID, leadID: s.LeadID, termsDays: s.TermsDays, limitPaise: s.LimitPaise, hold: s.Hold,
		holdReason: s.HoldReason, version: s.Version, updatedBy: s.UpdatedBy, updatedAt: s.UpdatedAt,
	}
}

// TenantID is the company.
func (a *Account) TenantID() tenant.ID { return a.tenantID }

// LeadID is the customer lead.
func (a *Account) LeadID() string { return a.leadID }

// TermsDays is the customer's own credit terms, nil = the company default.
func (a *Account) TermsDays() *int { return a.termsDays }

// LimitPaise is the customer's own credit limit, nil = the company default.
func (a *Account) LimitPaise() *int64 { return a.limitPaise }

// Hold is the manual hold mode.
func (a *Account) Hold() Hold { return a.hold }

// HoldReason is why a manual hold was set.
func (a *Account) HoldReason() string { return a.holdReason }

// Version is 0 for an account never stored, then 1, 2, ...
func (a *Account) Version() int64 { return a.version }

// UpdatedAt is when the account last changed (zero for an account never stored).
func (a *Account) UpdatedAt() time.Time { return a.updatedAt }

// UpdatedBy is who last changed it.
func (a *Account) UpdatedBy() membership.ID { return a.updatedBy }

// ChangeInput is the whole new setting of the account (a PUT: nil terms or limit restore the default).
type ChangeInput struct {
	TermsDays  *int
	LimitPaise *int64
	Hold       Hold
	HoldReason string
	Reason     string
	By         membership.ID
	Now        time.Time
}

// Change replaces the account's terms, limit and hold, bumping its version and recording the
// change for the history. A refused change leaves the account untouched.
func (a *Account) Change(in ChangeInput) error {
	reason := strings.TrimSpace(in.Reason)
	holdReason := strings.TrimSpace(in.HoldReason)
	switch {
	case reason == "":
		return fmt.Errorf("%w: a reason is required", ErrInvalid)
	case len([]rune(reason)) > MaxReasonChars || len([]rune(holdReason)) > MaxReasonChars:
		return fmt.Errorf("%w: reasons are at most %d characters", ErrInvalid, MaxReasonChars)
	case !in.Hold.IsValid():
		return fmt.Errorf("%w: hold %q is not known", ErrInvalid, in.Hold)
	case in.TermsDays != nil && (*in.TermsDays < 0 || *in.TermsDays > 365):
		return fmt.Errorf("%w: terms are 0 to 365 days", ErrInvalid)
	case in.LimitPaise != nil && *in.LimitPaise < 0:
		return fmt.Errorf("%w: the limit may not be negative", ErrInvalid)
	}
	a.termsDays, a.limitPaise, a.hold, a.holdReason = in.TermsDays, in.LimitPaise, in.Hold, holdReason
	a.version++
	a.updatedBy, a.updatedAt = in.By, in.Now
	a.changes = append(a.changes, Change{
		Version: a.version, TermsDays: in.TermsDays, LimitPaise: in.LimitPaise, Hold: in.Hold,
		HoldReason: holdReason, Reason: reason, By: in.By, At: in.Now,
	})
	return nil
}

// PullChanges returns the changes applied since load and clears them.
func (a *Account) PullChanges() []Change {
	out := a.changes
	a.changes = nil
	return out
}

// Repository persists accounts. It owns the transaction unless the caller's unit of work is open on ctx.
type Repository interface {
	// GetByID returns the stored account, or a [NewAccount] when none is stored.
	GetByID(ctx context.Context, tenantID tenant.ID, leadID string) (*Account, error)
	// UpdateByID loads the account under a lock (a [NewAccount] when none is stored), runs fn and
	// persists with its history when fn answers (true, nil). expectedVersion must be the stored version
	// ([ErrVersionConflict] otherwise); a negative value skips the check.
	UpdateByID(ctx context.Context, tenantID tenant.ID, leadID string, expectedVersion int64, fn func(*Account) (bool, error)) error
	// AddMany stores the accounts a workbook import chunk created ([NewImported], every one of tenantID,
	// each for a new customer lead), with their history change, in one statement per table, joining the
	// transaction on ctx (the chunk's).
	AddMany(ctx context.Context, tenantID tenant.ID, accounts []*Account) error
	// ListTermsDays answers, among leadIDs, the customers whose account sets its own credit terms, with
	// those terms (a customer missing from the answer is on the company default). One statement, joining
	// the transaction on ctx.
	ListTermsDays(ctx context.Context, tenantID tenant.ID, leadIDs []string) (map[string]int, error)
}

// Exposure is what one customer owes or will owe: open receivables, the unpaid part of orders
// confirmed but not yet invoiced, and the oldest due date among the open receivables.
type Exposure struct {
	ReceivablePaise int64
	UnbilledPaise   int64
	OldestDueOn     *time.Time
	// OverduePaise is the part of the receivables whose due date is before the cutoff asked for.
	OverduePaise int64
}

// TotalPaise is the whole exposure.
func (e Exposure) TotalPaise() int64 { return e.ReceivablePaise + e.UnbilledPaise }

// ExposureReader answers one customer's credit position and serialises the writers of it.
type ExposureReader interface {
	// Exposure reads the customer's position through the transaction on ctx; overdueBefore is the
	// cutoff for [Exposure.OverduePaise] (receivables due before it).
	Exposure(ctx context.Context, tenantID tenant.ID, leadID string, overdueBefore time.Time) (Exposure, error)
	// LockCredit takes the customer's credit lock for the rest of the transaction on ctx.
	LockCredit(ctx context.Context, tenantID tenant.ID, leadID string) error
}

// ResolveTerms is the credit terms an order is confirmed under: its own override, else [TermsOr]
// the customer's and the company default.
func ResolveTerms(orderTerms *int, a *Account, companyDefault int) int {
	if orderTerms != nil {
		return *orderTerms
	}
	var own *int
	if a != nil {
		own = a.termsDays
	}
	return TermsOr(own, companyDefault)
}

// TermsOr is a customer's credit terms: its own (customerTerms, nil when the customer has none set),
// else the company default. An order and an imported opening bill both resolve terms by it.
func TermsOr(customerTerms *int, companyDefault int) int {
	if customerTerms != nil {
		return *customerTerms
	}
	return companyDefault
}

// Reason is why the credit gate stops an order.
type Reason string

// The closed set (wire values).
const (
	ReasonOverLimit Reason = "over_limit"
	ReasonOverdue   Reason = "overdue"
	ReasonOnHold    Reason = "on_hold"
)

// GateInput is everything the gate reads. Exposure is open receivables plus orders confirmed but
// not yet invoiced; OldestDueOn is the oldest due date among open receivables.
type GateInput struct {
	Enabled           bool
	Enforcement       string // "warn" or "block"
	DefaultLimitPaise int64
	BlockOnOverdue    bool
	OverdueGraceDays  int
	Account           *Account
	ExposurePaise     int64
	OrderTotalPaise   int64
	OldestDueOn       *time.Time
	Today             time.Time // the business date
}

// Decision is the gate's answer. Blocked stops the confirm; Warned lets it through with the reasons.
type Decision struct {
	Reasons       []Reason
	Blocked       bool
	Warned        bool
	LimitPaise    int64 // the effective limit, 0 = none
	ExposurePaise int64
}

func (in GateInput) limit() int64 {
	if in.Account != nil && in.Account.limitPaise != nil {
		return *in.Account.limitPaise
	}
	return in.DefaultLimitPaise
}

func (in GateInput) hold() Hold {
	if in.Account == nil {
		return HoldAuto
	}
	return in.Account.hold
}

func (in GateInput) overdue() bool {
	if !in.BlockOnOverdue || in.OldestDueOn == nil {
		return false
	}
	return in.OldestDueOn.AddDate(0, 0, in.OverdueGraceDays).Before(in.Today)
}

// Evaluate is the credit gate. A manual hold ("on") always blocks; "off" never holds; "auto"
// applies the limit and overdue rules, which block under enforcement "block" and warn under "warn".
// With credit rules off the answer is empty.
func Evaluate(in GateInput) Decision {
	d := Decision{LimitPaise: in.limit(), ExposurePaise: in.ExposurePaise}
	if !in.Enabled {
		return d
	}
	switch in.hold() {
	case HoldOff:
		return d
	case HoldOn:
		d.Reasons, d.Blocked = []Reason{ReasonOnHold}, true
		return d
	}
	if lim := in.limit(); lim > 0 && in.ExposurePaise+in.OrderTotalPaise > lim {
		d.Reasons = append(d.Reasons, ReasonOverLimit)
	}
	if in.overdue() {
		d.Reasons = append(d.Reasons, ReasonOverdue)
	}
	if len(d.Reasons) > 0 {
		d.Blocked = in.Enforcement != "warn"
		d.Warned = !d.Blocked
	}
	return d
}

// State is the account's standing, for display.
type State string

// The closed set (wire values).
const (
	StateOK        State = "ok"
	StateOverLimit State = "over_limit"
	StateOverdue   State = "overdue"
	StateOnHold    State = "on_hold"
)

// StateOf ranks the reasons the gate would give for the exposure alone (no new order):
// on hold, then overdue, then over limit.
func StateOf(in GateInput) State {
	in.OrderTotalPaise = 0
	in.Enforcement = "block"
	d := Evaluate(in)
	switch {
	case len(d.Reasons) == 0:
		return StateOK
	case d.Reasons[0] == ReasonOnHold:
		return StateOnHold
	}
	for _, r := range d.Reasons {
		if r == ReasonOverdue {
			return StateOverdue
		}
	}
	return StateOverLimit
}
