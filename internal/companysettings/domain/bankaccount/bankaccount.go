// Package bankaccount is a company bank account a deposit slip is paid into (design
// cheque-deposits-design.md). An account is deactivated, never deleted: a slip keeps the label it was
// paid into. Pure rules, no infrastructure.
package bankaccount

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid is the sentinel for a refused value. Map to HTTP 422.
var ErrInvalid = errors.New("bank account: invalid")

// ErrNotFound is the answer for no account with that id in the caller's company. Map to HTTP 404.
var ErrNotFound = errors.New("bank account: not found")

// ID is a UUIDv7.
type ID string

// String returns the UUID text.
func (id ID) String() string { return string(id) }

var (
	ifscRE   = regexp.MustCompile(`^[A-Z]{4}0[A-Z0-9]{6}$`)
	numberRE = regexp.MustCompile(`^[0-9]{6,20}$`)
)

// Fields are the editable facts of an account.
type Fields struct {
	Name          string // what the company calls it ("HDFC current")
	Bank          string
	Branch        string
	IFSC          string
	AccountNumber string
}

func (f Fields) clean() (Fields, error) {
	f.Name, f.Bank, f.Branch = strings.TrimSpace(f.Name), strings.TrimSpace(f.Bank), strings.TrimSpace(f.Branch)
	f.IFSC, f.AccountNumber = strings.ToUpper(strings.TrimSpace(f.IFSC)), strings.TrimSpace(f.AccountNumber)
	switch {
	case f.Name == "" || len([]rune(f.Name)) > 100:
		return f, fmt.Errorf("%w: name is 1 to 100 characters", ErrInvalid)
	case f.Bank == "" || len([]rune(f.Bank)) > 100:
		return f, fmt.Errorf("%w: bank is 1 to 100 characters", ErrInvalid)
	case len([]rune(f.Branch)) > 100:
		return f, fmt.Errorf("%w: branch is at most 100 characters", ErrInvalid)
	case !ifscRE.MatchString(f.IFSC):
		return f, fmt.Errorf("%w: ifsc is 4 letters, a 0, then 6 letters or digits", ErrInvalid)
	case !numberRE.MatchString(f.AccountNumber):
		return f, fmt.Errorf("%w: account number is 6 to 20 digits", ErrInvalid)
	}
	return f, nil
}

// Account is the aggregate root.
type Account struct {
	id        ID
	tenantID  tenant.ID
	fields    Fields
	active    bool
	createdAt time.Time
	updatedAt time.Time
	createdBy membership.ID
}

// NewAccount creates an active account.
func NewAccount(id ID, tenantID tenant.ID, f Fields, by membership.ID, now time.Time) (*Account, error) {
	if id == "" || tenantID == "" || by == "" || now.IsZero() {
		return nil, fmt.Errorf("%w: id, tenant, creator and time required", ErrInvalid)
	}
	f, err := f.clean()
	if err != nil {
		return nil, err
	}
	return &Account{id: id, tenantID: tenantID, fields: f, active: true, createdAt: now, updatedAt: now, createdBy: by}, nil
}

// Snapshot is the stored shape of an account, for [UnmarshalFromDB].
type Snapshot struct {
	ID        ID
	TenantID  tenant.ID
	Fields    Fields
	Active    bool
	CreatedAt time.Time
	UpdatedAt time.Time
	CreatedBy membership.ID
}

// UnmarshalFromDB rehydrates a stored account; it does not validate.
func UnmarshalFromDB(s Snapshot) *Account {
	return &Account{id: s.ID, tenantID: s.TenantID, fields: s.Fields, active: s.Active, createdAt: s.CreatedAt, updatedAt: s.UpdatedAt, createdBy: s.CreatedBy}
}

// Edit replaces the account's facts.
func (a *Account) Edit(f Fields, now time.Time) error {
	f, err := f.clean()
	if err != nil {
		return err
	}
	a.fields, a.updatedAt = f, now
	return nil
}

// Activate makes the account take new deposit slips again.
func (a *Account) Activate(now time.Time) {
	a.active, a.updatedAt = true, now
}

// Deactivate stops the account taking new deposit slips; the slips already paid into it keep their label.
func (a *Account) Deactivate(now time.Time) {
	a.active, a.updatedAt = false, now
}

// ID is the account id.
func (a *Account) ID() ID { return a.id }

// TenantID is the company.
func (a *Account) TenantID() tenant.ID { return a.tenantID }

// Fields are the account's facts.
func (a *Account) Fields() Fields { return a.fields }

// Active reports whether a slip can be paid into it.
func (a *Account) Active() bool { return a.active }

// CreatedAt is when it was added.
func (a *Account) CreatedAt() time.Time { return a.createdAt }

// UpdatedAt is when it last changed.
func (a *Account) UpdatedAt() time.Time { return a.updatedAt }

// CreatedBy is the member who added it.
func (a *Account) CreatedBy() membership.ID { return a.createdBy }

// Label is what a deposit slip prints for the account: "HDFC current, HDFC Bank, Andheri, ****1234".
func (a *Account) Label() string {
	parts := []string{a.fields.Name, a.fields.Bank}
	if a.fields.Branch != "" {
		parts = append(parts, a.fields.Branch)
	}
	parts = append(parts, MaskedNumber(a.fields.AccountNumber))
	return strings.Join(parts, ", ")
}

// MaskedNumber shows the last four digits only.
func MaskedNumber(n string) string {
	if len(n) <= 4 {
		return n
	}
	return "****" + n[len(n)-4:]
}

// Repository persists accounts. It owns the transaction of UpdateByID unless the caller's unit of work
// is open on ctx.
type Repository interface {
	// Add stores a new account.
	Add(ctx context.Context, a *Account) error
	// GetByID returns the account or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Account, error)
	// UpdateByID loads the account under a row lock, runs fn and persists when fn answers (true, nil).
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, fn func(*Account) (bool, error)) error
}
