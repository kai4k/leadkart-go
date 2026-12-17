package creditapplication

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// DocRef names one target document: an invoice or an opening receivable.
type DocRef struct {
	Kind TargetKind
	ID   string
}

// Balance is what one target owes, as the caller read it under the customer's money lock.
type Balance struct {
	Ref DocRef
	// PartyID is the customer lead the document belongs to.
	PartyID string
	// DocumentDate is the document's date: an opening's bill_date, an invoice's business day of issued_at.
	DocumentDate time.Time
	// OutstandingPaise is what the document still owes (negative when it holds credit).
	OutstandingPaise int64
	// OnAccount is true for an opening receivable that is a credit itself (an on-account opening): never a target.
	OnAccount bool
	// ReceivableOpening is true for an invoice issued whose receivable has not opened yet (its money step follows the
	// issue by event): it has no balance, so OutstandingPaise is 0 and means nothing. Never a target or a source until it
	// opens (receivable.ErrOpening, 409 receivable_opening).
	ReceivableOpening bool
	// OrderSettling is true for an invoice whose order is cancelled and has no settlement yet (final money review I1,
	// re-review N2 and N3): frozen until the cancel's settlement runs, which alone decides that money on the figures the
	// cancel showed: neither a target nor a source, and no application in or out of it is reversed ([ErrOrderSettling]).
	// Once the settlement is recorded the normal rules apply again (a cheque that bounced after a settled refund leaves
	// the invoice owing, and money paid for it is applied to it).
	OrderSettling bool
}

// BalanceReader reads what documents owe. It is a plain read, meant to run under the caller's money lock (P) in the
// transaction that adds the batch, so [CheckLines] sees the numbers the write will change; a writer may also read it
// before P for what never changes (a document's customer, that it exists). An unknown ref is absent from the map; the
// caller answers a settlement.LineError of ErrNotFound for it. offsetMinutes is the company's business-day offset
// east of UTC (an invoice is dated by the business day of its issue), which the writer read once with its business day.
type BalanceReader interface {
	Balances(ctx context.Context, tid tenant.ID, offsetMinutes int, refs []DocRef) (map[DocRef]Balance, error)
}

// ImportReader reads what one opening-balances import's openings owe now (apply credit 3): the credits and the open
// bills of the import, as [settlement.ImportDocument]s in no particular order (the caller groups them by party). It joins the caller's transaction, so a write
// reads a party under that party's money lock. An import the company has no opening of is [settlement.ErrImportNotFound].
type ImportReader interface {
	// ImportDocuments reads every party of the import.
	ImportDocuments(ctx context.Context, tid tenant.ID, importID string) ([]settlement.ImportDocument, error)
	// ImportPartyDocuments reads one party's documents of the import (none when the party has no credit or open bill).
	ImportPartyDocuments(ctx context.Context, tid tenant.ID, importID, partyID string) ([]settlement.ImportDocument, error)
}
