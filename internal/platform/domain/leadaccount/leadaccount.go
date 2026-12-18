// Package leadaccount defines the LeadAccount aggregate: a company's marketplace account, its paisa wallet and the
// entitlement (free allowance) LeadKart staff set (design 2026-12-17 w2-marketplace, calls 2 and 25). One row per
// company, one aggregate, one lock: allowance, daily cap and balance are one money boundary, so a purchase takes
// them together (ADR 0059, ADR 0065 amendment).
//
// A purchase is a saga between the platform lead (it holds the sale limit) and this account: the account takes the
// allowance or declines, in its own transaction. Every answer (a charge or a decline) appends one ledger entry per purchase, which is
// how a redelivered charge is a no-op. Money is integer paisa, never float.
package leadaccount

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
)

// TenantID is the account's key (the company).
type TenantID string

// IsZero reports whether t is unset.
func (t TenantID) IsZero() bool { return t == "" }

// String returns the underlying UUID string.
func (t TenantID) String() string { return string(t) }

// maxReason bounds the staff reason an entitlement change carries.
const maxReason = 500

// LeadAccount is the aggregate root: one per company.
type LeadAccount struct {
	tenantID         TenantID
	companyName      string
	companySlug      string
	balancePaisa     int64
	entitlement      Entitlement
	allowanceUsed    int
	usedOn           time.Time // the IST business day usedToday counts; zero before the first charge
	usedToday        int
	version          int64
	createdAt        time.Time
	updatedAt        time.Time
	entitlementSetAt *time.Time
	entitlementSetBy string
	entries          []Entry
	events           []Event
}

// NewForTenant constructs a company's account: paid mode, empty wallet. Created when the company registers.
func NewForTenant(tenantID TenantID, companyName, companySlug string, now time.Time) (*LeadAccount, error) {
	if _, err := uuid.Parse(strings.TrimSpace(tenantID.String())); err != nil {
		return nil, fmt.Errorf("%w: tenant id is not a uuid", ErrInvalid)
	}
	name, slug := strings.TrimSpace(companyName), strings.TrimSpace(companySlug)
	if name == "" || slug == "" {
		return nil, fmt.Errorf("%w: company name and slug are required", ErrInvalid)
	}
	if now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	return &LeadAccount{
		tenantID: tenantID, companyName: name, companySlug: slug,
		entitlement: Entitlement{Mode: ModePaid}, version: 1, createdAt: now, updatedAt: now,
	}, nil
}

// Snapshot is the persistence DTO [UnmarshalFromDB] rehydrates from.
type Snapshot struct {
	TenantID         TenantID
	CompanyName      string
	CompanySlug      string
	BalancePaisa     int64
	Entitlement      Entitlement
	AllowanceUsed    int
	UsedOn           time.Time
	UsedToday        int
	Version          int64
	CreatedAt        time.Time
	UpdatedAt        time.Time
	EntitlementSetAt *time.Time
	EntitlementSetBy string
}

// UnmarshalFromDB rehydrates the aggregate without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *LeadAccount {
	return &LeadAccount{
		tenantID: s.TenantID, companyName: s.CompanyName, companySlug: s.CompanySlug, balancePaisa: s.BalancePaisa,
		entitlement: s.Entitlement, allowanceUsed: s.AllowanceUsed, usedOn: s.UsedOn, usedToday: s.UsedToday,
		version: s.Version, createdAt: s.CreatedAt, updatedAt: s.UpdatedAt,
		entitlementSetAt: s.EntitlementSetAt, entitlementSetBy: s.EntitlementSetBy,
	}
}

// ----- Getters ---------------------------------------------------------------

// TenantID is the company.
func (a *LeadAccount) TenantID() TenantID { return a.tenantID }

// CompanyName is the company's display name, kept from its registration and profile events.
func (a *LeadAccount) CompanyName() string { return a.companyName }

// CompanySlug is the company's slug (it never changes).
func (a *LeadAccount) CompanySlug() string { return a.companySlug }

// BalancePaisa is the wallet balance.
func (a *LeadAccount) BalancePaisa() int64 { return a.balancePaisa }

// Entitlement is what staff granted.
func (a *LeadAccount) Entitlement() Entitlement { return a.entitlement }

// AllowanceUsed counts every purchase the allowance took.
func (a *LeadAccount) AllowanceUsed() int { return a.allowanceUsed }

// UsedOn is the IST business day UsedToday counts (zero before the first charge).
func (a *LeadAccount) UsedOn() time.Time { return a.usedOn }

// UsedToday counts the purchases charged on UsedOn.
func (a *LeadAccount) UsedToday() int { return a.usedToday }

// Version is the row's version.
func (a *LeadAccount) Version() int64 { return a.version }

// CreatedAt is when the account was created.
func (a *LeadAccount) CreatedAt() time.Time { return a.createdAt }

// UpdatedAt is the last change.
func (a *LeadAccount) UpdatedAt() time.Time { return a.updatedAt }

// EntitlementSetAt is when staff last set the entitlement (nil: never).
func (a *LeadAccount) EntitlementSetAt() *time.Time { return a.entitlementSetAt }

// EntitlementSetBy is the operator person who last set it ("" : never).
func (a *LeadAccount) EntitlementSetBy() string { return a.entitlementSetBy }

// UsedTodayAt is the count of purchases charged on the IST business day of now (0 on a new day).
func (a *LeadAccount) UsedTodayAt(now time.Time) int {
	if a.usedOn.IsZero() || !dateOf(a.usedOn).Equal(BusinessDay(now)) {
		return 0
	}
	return a.usedToday
}

// ----- Behaviour ---------------------------------------------------------------

// ChangeEntitlement replaces the entitlement. Staff name themselves and a reason (1 to 500 characters). What the
// allowance already took stays counted: lowering the total below it leaves the allowance exhausted.
func (a *LeadAccount) ChangeEntitlement(e Entitlement, byPerson, reason string, now time.Time) error {
	if _, err := uuid.Parse(strings.TrimSpace(byPerson)); err != nil {
		return fmt.Errorf("%w: the operator person is required", ErrInvalid)
	}
	reason, err := fieldcheck.Text(ErrInvalid, "reason", reason, maxReason, false)
	if err != nil {
		return err
	}
	a.entitlement = e
	a.entitlementSetAt, a.entitlementSetBy = &now, byPerson
	a.updatedAt = now
	a.events = append(a.events, EntitlementSetEvent{TenantID: a.tenantID, Entitlement: e, SetBy: byPerson, Reason: reason, At: now})
	return nil
}

// Rename records the company's display name (its profile changed). A blank name is ignored.
func (a *LeadAccount) Rename(name string) {
	if name = strings.TrimSpace(name); name != "" && name != a.companyName {
		a.companyName = name
	}
}

// Charge is what a purchase cost the company.
type Charge struct {
	Mode           PricingMode
	AmountPaisa    int64
	ListPricePaisa int64
	// AllowanceTotal and AllowanceLeft are nil for an unlimited allowance.
	AllowanceTotal *int
	AllowanceLeft  *int
	// DailyCapReached: this purchase was the last of today's cap.
	DailyCapReached bool
}

// Charge takes a purchase of the given list price: in complimentary mode one unit of the allowance, within its end
// date and daily cap, for no money; it appends the ledger entry (one per purchase and kind). Paid mode refuses with
// [ErrPaidModeUnavailable] until the gateway exists (a wallet-funder seam, named here only). Refusals change nothing.
func (a *LeadAccount) Charge(purchaseID string, listPricePaisa int64, now time.Time) (Charge, error) {
	if _, err := uuid.Parse(strings.TrimSpace(purchaseID)); err != nil {
		return Charge{}, fmt.Errorf("%w: purchase id is not a uuid", ErrInvalid)
	}
	if listPricePaisa < 0 {
		return Charge{}, fmt.Errorf("%w: list price must not be negative", ErrInvalid)
	}
	today := BusinessDay(now)
	// The business day only moves forward: a clock behind the recorded day (a worker skew) counts on that day.
	if last := dateOf(a.usedOn); last.After(today) {
		today = last
	}
	usedToday := 0
	if dateOf(a.usedOn).Equal(today) {
		usedToday = a.usedToday
	}
	if err := a.entitlement.Refusal(a.allowanceUsed, usedToday, today); err != nil {
		return Charge{}, err
	}
	a.allowanceUsed++
	a.usedOn, a.usedToday = today, usedToday+1
	a.updatedAt = now
	a.entries = append(a.entries, Entry{
		TenantID: a.tenantID, Kind: EntryComplimentaryUse, PurchaseID: purchaseID,
		AmountPaisa: 0, ListPricePaisa: listPricePaisa, BalanceAfterPaisa: a.balancePaisa,
		AllowanceUsedAfter: a.allowanceUsed, At: now,
	})
	c := Charge{Mode: ModeComplimentary, AmountPaisa: 0, ListPricePaisa: listPricePaisa, AllowanceTotal: cloneInt(a.entitlement.AllowanceTotal)}
	if t := a.entitlement.AllowanceTotal; t != nil {
		left := max(*t-a.allowanceUsed, 0)
		c.AllowanceLeft = &left
	}
	c.DailyCapReached = a.entitlement.DailyCap != nil && a.usedToday >= *a.entitlement.DailyCap
	return c, nil
}

// PullEntries drains the ledger entries appended since the last pull.
func (a *LeadAccount) PullEntries() []Entry {
	out := a.entries
	a.entries = nil
	return out
}

// PullEvents drains the recorded domain events.
func (a *LeadAccount) PullEvents() []Event {
	out := a.events
	a.events = nil
	return out
}

// Answer is the account's final answer to a purchase request: the charge it took, or the code of the refusal it
// recorded.
type Answer struct {
	Charge       Charge
	DeclinedCode string
}

// Declined reports whether the account refused the purchase.
func (a Answer) Declined() bool { return a.DeclinedCode != "" }

// Answer answers a purchase request once and for all: it charges the purchase, or, when the entitlement refuses, appends
// a declined ledger entry (amount 0, the refusal's code, balance and allowance as they were) and answers the decline. The
// answer is the entry: the ledger holds at most one per purchase, so the repository turns a second answer into
// [ErrEntryExists] and writes nothing, however the entitlement has changed since. A malformed request is an error, not
// an answer.
func (a *LeadAccount) Answer(purchaseID string, listPricePaisa int64, now time.Time) (Answer, error) {
	c, err := a.Charge(purchaseID, listPricePaisa, now)
	if err == nil {
		return Answer{Charge: c}, nil
	}
	code := CodeOf(err)
	if code == "" {
		return Answer{}, err
	}
	a.entries = append(a.entries, Entry{
		TenantID: a.tenantID, Kind: EntryDeclined, PurchaseID: purchaseID, AmountPaisa: 0, ListPricePaisa: listPricePaisa,
		BalanceAfterPaisa: a.balancePaisa, AllowanceUsedAfter: a.allowanceUsed, At: now, Code: code,
	})
	return Answer{DeclinedCode: code}, nil
}
