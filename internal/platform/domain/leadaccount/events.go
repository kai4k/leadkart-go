package leadaccount

import "time"

// Event is the sealed marker interface of the account's domain events.
type Event interface{ isLeadAccountEvent() }

// EntitlementSetEvent records that staff set a company's entitlement.
type EntitlementSetEvent struct {
	TenantID    TenantID
	Entitlement Entitlement
	SetBy       string // the operator person
	Reason      string
	At          time.Time
}

func (EntitlementSetEvent) isLeadAccountEvent() {}

// EntryKind is what a ledger entry records.
type EntryKind string

const (
	// EntryComplimentaryUse is one unit of the free allowance taken by a purchase (amount 0).
	EntryComplimentaryUse EntryKind = "complimentary_use"
	// EntryCharge is a purchase charged to the wallet. Nothing writes one until the gateway exists.
	EntryCharge EntryKind = "charge"
	// EntryDeclined is the account's refusal of a purchase: amount 0, the refusal's code, the balance and the allowance as
	// they were. The account's answer for a purchase is final, so a refusal is recorded like a charge and a purchase has
	// at most one entry of any kind. Statements and wallet summaries leave it out: it moved nothing.
	EntryDeclined EntryKind = "declined"
)

// Entry is one append-only line of the account's ledger. The account writes at most one per purchase: its answer.
type Entry struct {
	TenantID           TenantID
	Kind               EntryKind
	PurchaseID         string
	AmountPaisa        int64
	ListPricePaisa     int64
	BalanceAfterPaisa  int64
	AllowanceUsedAfter int
	At                 time.Time
	// Code is the refusal's code on a declined entry, empty on the others.
	Code string
}
