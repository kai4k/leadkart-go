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
)

// Entry is one append-only line of the account's ledger. The account writes one per (purchase, kind).
type Entry struct {
	TenantID           TenantID
	Kind               EntryKind
	PurchaseID         string
	AmountPaisa        int64
	ListPricePaisa     int64
	BalanceAfterPaisa  int64
	AllowanceUsedAfter int
	At                 time.Time
}
