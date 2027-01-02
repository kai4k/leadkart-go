// Package stockrequest is Inventory's decision ledger of the saga requests other modules send it (design
// X4E §1): the shipment of an order's hold, the receipt of a purchase, the return of quarantined units to
// the maker. A request is decided once, in the same transaction as its effect and its answer; a request
// already in the ledger is answered again from it and changes nothing, so a redelivery, a replayed dead
// letter and a late stale request can never act twice or act differently.
package stockrequest

import (
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrInvalid is a request the ledger cannot record.
var ErrInvalid = errs.New(errs.KindInvalidInput, "stock_request", "invalid stock request")

// ErrNotFound is the answer of a lookup of a request that was never decided.
var ErrNotFound = errs.New(errs.KindNotFound, "stock_request", "stock request not found")

// ID is a request id: a dispatch attempt id, a goods receipt id or a debit note id.
type ID string

// String returns the id as text.
func (i ID) String() string { return string(i) }

// Kind names what the request asked of Inventory.
type Kind string

// The kinds of request.
const (
	// KindOrderShipment ships an order's hold (the goods leave).
	KindOrderShipment Kind = "order_shipment"
	// KindPurchaseReceipt takes a goods receipt's product lines into stock.
	KindPurchaseReceipt Kind = "purchase_receipt"
	// KindMakerReturn sends quarantined units back to the maker on a debit note.
	KindMakerReturn Kind = "maker_return"
	// KindOrderReservation reserves a confirmed order's stock (its request id is minted by the confirm). Refused
	// order_reopened when the order was sent back to quotation before the reserve ran: the reserve then moves nothing;
	// stock_short when the stock was not there (nothing held).
	KindOrderReservation Kind = "order_reservation"
	// KindOrderRelease releases what an order sent back to quotation still holds; always done (nothing held, nothing moved).
	KindOrderRelease Kind = "order_release"
	// KindPurchaseReversal takes a cancelled goods receipt's units back out of their batches (its request id is
	// the cancel attempt).
	KindPurchaseReversal Kind = "purchase_reversal"
	// KindCustomerReturn takes the goods of a credit note back into their batches (its request id is the note);
	// always done, and answered from the note id alone.
	KindCustomerReturn Kind = "customer_return"
	// KindMakerReturnReversal takes back what a cancelled debit note returned; always done, and never answered.
	KindMakerReturnReversal Kind = "maker_return_reversal"
	// KindCustomerReturnReversal takes a reversed credit note's returned goods back out (its request id is the
	// reversal attempt).
	KindCustomerReturnReversal Kind = "customer_return_reversal"
)

// Outcome is how the request was decided.
type Outcome string

// The outcomes.
const (
	// OutcomeDone: the stock moved.
	OutcomeDone Outcome = "done"
	// OutcomeRefused: nothing moved; Reason says why.
	OutcomeRefused Outcome = "refused"
)

// Reason is the wire code of a refusal, from the closed list of its kind.
type Reason string

// The reasons a request is refused.
const (
	ReasonOrderStockNotHeld  Reason = "order_stock_not_held"
	ReasonOrderStockMismatch Reason = "order_stock_mismatch"
	ReasonOrderStockExpired  Reason = "order_stock_expired"
	ReasonProductNotFound    Reason = "product_not_found"
	ReasonProductInactive    Reason = "product_inactive"
	ReasonBatchMismatch      Reason = "batch_mismatch"
	ReasonBatchExpired       Reason = "batch_expired"
	ReasonInvalidBatch       Reason = "invalid_batch"
	ReasonBatchNotFound      Reason = "batch_not_found"
	ReasonNotQuarantined     Reason = "not_quarantined"
	ReasonOrderReopened      Reason = "order_reopened"
	ReasonStockShort         Reason = "stock_short"
	ReasonStockMoved         Reason = "stock_moved"
	ReasonAbandoned          Reason = "abandoned"
)

// reasonsOf is the closed list of reasons per kind.
var reasonsOf = map[Kind][]Reason{
	KindOrderShipment:    {ReasonOrderStockNotHeld, ReasonOrderStockMismatch, ReasonOrderStockExpired},
	KindPurchaseReceipt:  {ReasonProductNotFound, ReasonProductInactive, ReasonBatchMismatch, ReasonBatchExpired, ReasonInvalidBatch, ReasonAbandoned},
	KindMakerReturn:      {ReasonBatchNotFound, ReasonNotQuarantined, ReasonAbandoned},
	KindOrderReservation: {ReasonOrderReopened, ReasonStockShort},
	KindPurchaseReversal: {ReasonStockMoved, ReasonBatchNotFound, ReasonAbandoned},
	// a release is never refused: an empty list, not none (none is an unknown kind)
	KindOrderRelease:           {},
	KindCustomerReturn:         {},
	KindMakerReturnReversal:    {},
	KindCustomerReturnReversal: {ReasonStockMoved, ReasonBatchNotFound, ReasonAbandoned},
}

// ReasonsOf is the closed list of refusal reasons of a kind (a copy). It is the one source of the list: the
// constructor of a refusal checks against it, and a contract test in cmd/api compares the shipment list with
// the one Orders accepts (its dispatchrequest.Reason).
func ReasonsOf(k Kind) []Reason { return slices.Clone(reasonsOf[k]) }

// Request is one decided request. Answer is the reply event as it was sent (the caller encodes it), so an
// answer repeated later is the same bytes.
type Request struct {
	id        ID
	tenantID  tenancy.ID
	kind      Kind
	sourceID  string
	outcome   Outcome
	reason    Reason
	answer    []byte
	actor     memberid.ID
	decidedAt time.Time
}

// NewDone records a request whose stock moved. sourceID names what the request is about (the order id,
// the receipt id, the note id).
func NewDone(id ID, tenantID tenancy.ID, kind Kind, sourceID string, answer []byte, actor memberid.ID, now time.Time) (*Request, error) {
	return build(id, tenantID, kind, sourceID, OutcomeDone, "", answer, actor, now)
}

// NewRefused records a request that moved nothing. The reason must be on the kind's closed list.
func NewRefused(id ID, tenantID tenancy.ID, kind Kind, sourceID string, reason Reason, answer []byte, actor memberid.ID, now time.Time) (*Request, error) {
	if !slices.Contains(reasonsOf[kind], reason) {
		return nil, fmt.Errorf("%w: reason %q is not a refusal of %q", ErrInvalid, reason, kind)
	}
	return build(id, tenantID, kind, sourceID, OutcomeRefused, reason, answer, actor, now)
}

func build(id ID, tenantID tenancy.ID, kind Kind, sourceID string, outcome Outcome, reason Reason, answer []byte, actor memberid.ID, now time.Time) (*Request, error) {
	switch {
	case id == "":
		return nil, fmt.Errorf("%w: id required", ErrInvalid)
	case tenantID.IsZero():
		return nil, fmt.Errorf("%w: tenant id required", ErrInvalid)
	case reasonsOf[kind] == nil:
		return nil, fmt.Errorf("%w: unknown kind %q", ErrInvalid, kind)
	case sourceID == "":
		return nil, fmt.Errorf("%w: source id required", ErrInvalid)
	case actor == "":
		return nil, fmt.Errorf("%w: the member it ran for is required", ErrInvalid)
	case len(answer) == 0:
		return nil, fmt.Errorf("%w: the answer is required", ErrInvalid)
	}
	return &Request{id: id, tenantID: tenantID, kind: kind, sourceID: sourceID, outcome: outcome, reason: reason,
		answer: slices.Clone(answer), actor: actor, decidedAt: now}, nil
}

// Snapshot is the stored shape of a request.
type Snapshot struct {
	ID        ID
	TenantID  tenancy.ID
	Kind      Kind
	SourceID  string
	Outcome   Outcome
	Reason    Reason
	Answer    []byte
	Actor     memberid.ID
	DecidedAt time.Time
}

// UnmarshalFromDB rehydrates a stored request. It validates nothing.
func UnmarshalFromDB(s Snapshot) *Request {
	return &Request{id: s.ID, tenantID: s.TenantID, kind: s.Kind, sourceID: s.SourceID, outcome: s.Outcome,
		reason: s.Reason, answer: s.Answer, actor: s.Actor, decidedAt: s.DecidedAt}
}

// ID returns the request id.
func (r *Request) ID() ID { return r.id }

// TenantID returns the company.
func (r *Request) TenantID() tenancy.ID { return r.tenantID }

// Kind returns what the request asked.
func (r *Request) Kind() Kind { return r.kind }

// SourceID returns what the request is about.
func (r *Request) SourceID() string { return r.sourceID }

// Outcome returns how it was decided.
func (r *Request) Outcome() Outcome { return r.outcome }

// Reason returns the refusal code; empty when done.
func (r *Request) Reason() Reason { return r.reason }

// Answer returns the reply event as sent (JSON).
func (r *Request) Answer() []byte { return slices.Clone(r.answer) }

// Actor returns the member the request ran for.
func (r *Request) Actor() memberid.ID { return r.actor }

// DecidedAt returns when it was decided.
func (r *Request) DecidedAt() time.Time { return r.decidedAt }
