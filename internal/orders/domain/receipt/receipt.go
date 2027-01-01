// Package receipt owns the [Receipt] aggregate: customer money received (RCT-0001), with or without bills (apply
// credit spec 2026-12-14). Its on-account amount is the part not yet set against an invoice or opening bill, its
// refunded amount the part paid back to the customer (advance refunds); the two never exceed the receipt.
//
// A receipt may be earmarked to an order as its token (the token saga, ADR 0086): pending until the order accepts
// it, then held, then applied to the order's invoice, or released with a reason. A pending or held receipt keeps
// its whole amount for the order: it is no credit source, cannot be refunded and is not in the credit to apply.
//
// A receipt by order_transfer is the money of a cancelled order kept as an advance (ruling Q3); only the cancel
// settlement builds one ([NewTransfer]). A receipt is never edited or deleted, only cancelled whole.
package receipt

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

// Sentinels.
var (
	// ErrInvalid is the sentinel for constructor and mutator invariant violations (422).
	ErrInvalid = errors.New("receipt: invalid")
	// ErrAlreadyCancelled — the receipt is cancelled already (409 already_cancelled).
	ErrAlreadyCancelled = errors.New("receipt: already cancelled")
	// ErrChequeUseRegister — a cheque is logged in the cheque register and becomes a payment when it clears (422
	// cheque_payment_use_register).
	ErrChequeUseRegister = errors.New("receipt: a cheque is logged in the cheque register")
	// ErrTransferBySettlementOnly — the method order_transfer is the cancel settlement's alone (422
	// validation_failed, errors.method = not_allowed).
	ErrTransferBySettlementOnly = errors.New("receipt: order_transfer is written by the order's cancel only")
	// ErrEarmarkTakesNoApplications — a token receipt for an order is whole: none of it is applied at entry (422).
	ErrEarmarkTakesNoApplications = errors.New("receipt: a receipt for an order takes no applications")
	// ErrEarmarkPending — the receipt waits for its order's answer and cannot be cancelled yet (409).
	ErrEarmarkPending = errors.New("receipt: still pending for its order")
	// ErrRefunded — part of the receipt was paid back: reverse the advance refunds first (409).
	ErrRefunded = errors.New("receipt: refunded")
	// ErrTransferNotReturned — an order_transfer receipt is cancelled only to undo a cheque of its order the bank
	// returned after the settlement; none has come back since (409).
	ErrTransferNotReturned = errors.New("receipt: no cheque of the transfer's order came back since its settlement")
)

// Limits mirroring the CHECK constraints of orders.receipts.
const (
	MaxReferenceChars    = 100
	MaxNotesChars        = 2000
	MaxCancelReasonChars = 500
)

// ID is the receipt primary key (UUIDv7).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// Earmark is where a receipt stands with the order it is earmarked to.
type Earmark string

// The closed set; they match the CHECK of orders.receipts.earmark.
const (
	EarmarkNone     Earmark = "none"
	EarmarkPending  Earmark = "pending"
	EarmarkHeld     Earmark = "held"
	EarmarkApplied  Earmark = "applied"
	EarmarkReleased Earmark = "released"
)

// ReleaseReason is why a released earmark let go of its order.
type ReleaseReason string

// The closed set; they match the CHECK of orders.receipts.earmark_reason.
const (
	ReleaseOrderCancelled        ReleaseReason = "order_cancelled"
	ReleaseTokenAlreadyRecorded  ReleaseReason = "token_already_recorded"
	ReleaseOrderNotAwaitingToken ReleaseReason = "order_not_awaiting_token"
	ReleaseReceiptCancelled      ReleaseReason = "receipt_cancelled"
)

// IsValid reports whether r is in the closed set.
func (r ReleaseReason) IsValid() bool {
	switch r {
	case ReleaseOrderCancelled, ReleaseTokenAlreadyRecorded, ReleaseOrderNotAwaitingToken, ReleaseReceiptCancelled:
		return true
	}
	return false
}

// NewInput is the input of [New].
type NewInput struct {
	ID             ID
	TenantID       tenancy.ID
	NumberSeq      int64
	CustomerLeadID string
	AmountPaise    int64
	Method         payment.Method
	Reference      string
	Notes          string
	ReceivedOn     time.Time
	// OrderID earmarks the receipt as the order's token (pending); "" for a plain receipt.
	OrderID string
	// AppliedPaise is what the entry sets against invoices and opening bills at once (the sum of its
	// applications), 0 to AmountPaise; the rest is on account. Always 0 for a receipt for an order.
	AppliedPaise int64
	By           memberid.ID
	// Actor is the membership the receipt's order steps move with, for a receipt for an order (the token): an operator's
	// session membership included, never the author. Empty means By (a member's own).
	Actor memberid.ID
	// OperatorPersonID is LeadKart's operator person when staff record the receipt inside the company's operator scope: then By is empty
	// (the receipt has exactly one author, the member By or this person; the session membership is never the author).
	OperatorPersonID string
	// Parties are what the receipt prints of the company and the customer, as recorded now.
	Parties invoice.Parties
	Now     time.Time
}

// TransferInput is the input of [NewTransfer].
type TransferInput struct {
	ID             ID
	TenantID       tenancy.ID
	NumberSeq      int64
	CustomerLeadID string
	// FromOrderID is the cancelled order whose money this is; OrderNumber its number (SO-0042), the reference.
	FromOrderID string
	OrderNumber string
	AmountPaise int64
	ReceivedOn  time.Time
	By          memberid.ID
	// OperatorPersonID as in [NewInput].
	OperatorPersonID string
	// Parties as in [NewInput].
	Parties invoice.Parties
	Now     time.Time
}

// Receipt is the aggregate root.
type Receipt struct {
	id             ID
	tenantID       tenancy.ID
	numberSeq      int64
	customerLeadID string
	amount         int64
	method         payment.Method
	fromOrderID    string
	reference      string
	receivedOn     time.Time
	notes          string
	onAccount      int64
	refunded       int64
	orderID        string
	earmark        Earmark
	earmarkReason  ReleaseReason
	version        int64
	createdAt      time.Time
	createdBy      creditapplication.Author
	// tokenRequestedAt is when the token request was last sent (a retry restarts the stall clock); nil: when it was recorded.
	tokenRequestedAt *time.Time
	cancelledAt      *time.Time
	cancelReason     string
	cancelledBy      creditapplication.Author
	// cancelRequest is the cancel's word to the order, kept with the cancel so "Try again" sends the same; nil while the
	// receipt stands.
	cancelRequest *CancelRequest
	parties       invoice.Parties
	events        []Event
}

// New constructs a receipt recorded by hand. A cheque is [ErrChequeUseRegister], the method order_transfer
// [ErrTransferBySettlementOnly]; a receipt for an order (OrderID set) starts pending and whole, with nothing
// applied ([ErrEarmarkTakesNoApplications]); AppliedPaise is 0 to the amount, the rest on account. It records
// [Recorded].
func New(in NewInput) (*Receipt, error) {
	switch in.Method {
	case payment.MethodCheque:
		return nil, ErrChequeUseRegister
	case payment.MethodOrderTransfer:
		return nil, ErrTransferBySettlementOnly
	}
	if !in.Method.IsValid() {
		return nil, fieldcheck.Invalid(ErrInvalid, "method", "invalid", "method %q not in catalogue", in.Method)
	}
	r, err := base(in.ID, in.TenantID, in.NumberSeq, in.CustomerLeadID, in.AmountPaise, in.ReceivedOn,
		creditapplication.Author{MembershipID: in.By, OperatorPersonID: in.OperatorPersonID}, in.Now)
	if err != nil {
		return nil, err
	}
	if r.reference, err = fieldcheck.Text(ErrInvalid, "reference", in.Reference, MaxReferenceChars, true); err != nil {
		return nil, err
	}
	if r.notes, err = fieldcheck.Text(ErrInvalid, "notes", in.Notes, MaxNotesChars, true); err != nil {
		return nil, err
	}
	r.method, r.earmark, r.parties = in.Method, EarmarkNone, in.Parties
	if in.OrderID != "" {
		if in.AppliedPaise != 0 {
			return nil, fmt.Errorf("%w: %d applied", ErrEarmarkTakesNoApplications, in.AppliedPaise)
		}
		if err := fieldcheck.UUID(ErrInvalid, "order_id", in.OrderID); err != nil {
			return nil, err
		}
		r.orderID, r.earmark = in.OrderID, EarmarkPending
	}
	if in.AppliedPaise < 0 || in.AppliedPaise > in.AmountPaise {
		return nil, fmt.Errorf("%w: applied (%d) is 0 to the receipt (%d)", ErrInvalid, in.AppliedPaise, in.AmountPaise)
	}
	r.onAccount = in.AmountPaise - in.AppliedPaise
	actor := in.Actor
	if actor == "" {
		actor = in.By // a member is the actor of their own receipt
	}
	if in.OrderID != "" {
		if err := fieldcheck.UUID(ErrInvalid, "actor", actor.String()); err != nil {
			return nil, err
		}
	} else {
		actor = "" // only a token has order steps to move
	}
	r.recordEvent(r.recordedEvent(actor))
	return r, nil
}

// CheckNew is [New]'s refusal of in, its number aside: a writer runs it before it takes the customer's money lock and
// the receipt's number, so a receipt the input alone refuses takes neither. It is pure: what it builds is dropped.
func CheckNew(in NewInput) error {
	in.NumberSeq = 1 // the number is taken last, once every check has passed
	_, err := New(in)
	return err
}

// NewTransfer constructs the receipt of an order's money kept as an advance when the order is cancelled (ruling
// Q3): method order_transfer, reference the order's number, no earmark, all of it on account. Only the cancel
// settlement calls it. It records [Recorded] with FromOrderID.
func NewTransfer(in TransferInput) (*Receipt, error) {
	r, err := base(in.ID, in.TenantID, in.NumberSeq, in.CustomerLeadID, in.AmountPaise, in.ReceivedOn,
		creditapplication.Author{MembershipID: in.By, OperatorPersonID: in.OperatorPersonID}, in.Now)
	if err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "from_order_id", in.FromOrderID); err != nil {
		return nil, err
	}
	if r.reference, err = fieldcheck.Text(ErrInvalid, "order_number", in.OrderNumber, MaxReferenceChars, false); err != nil {
		return nil, err
	}
	r.method, r.fromOrderID, r.earmark, r.onAccount = payment.MethodOrderTransfer, in.FromOrderID, EarmarkNone, in.AmountPaise
	r.parties = in.Parties
	r.recordEvent(r.recordedEvent("")) // a transfer is no token: no order steps move with it
	return r, nil
}

// base checks and holds what every new receipt has.
func base(id ID, tid tenancy.ID, seq int64, customer string, amount int64, receivedOn time.Time, by creditapplication.Author, now time.Time) (*Receipt, error) {
	for _, f := range [...]struct{ name, v string }{
		{"id", id.String()}, {"tenant_id", tid.String()}, {"customer_lead_id", customer},
	} {
		if err := fieldcheck.UUID(ErrInvalid, f.name, f.v); err != nil {
			return nil, err
		}
	}
	if seq <= 0 || receivedOn.IsZero() || now.IsZero() {
		return nil, fmt.Errorf("%w: number_seq, received_on and now are required", ErrInvalid)
	}
	if err := fieldcheck.Positive(ErrInvalid, "amount_paise", amount); err != nil {
		return nil, err
	}
	if err := by.Check(ErrInvalid); err != nil {
		return nil, err
	}
	return &Receipt{id: id, tenantID: tid, numberSeq: seq, customerLeadID: customer, amount: amount,
		receivedOn: fieldcheck.CalendarDate(receivedOn), createdAt: now.UTC(), createdBy: by}, nil
}

func (r *Receipt) recordedEvent(actor memberid.ID) Recorded {
	return Recorded{ReceiptID: r.id, TenantID: r.tenantID, Number: r.Number(), CustomerLeadID: r.customerLeadID, AmountPaise: r.amount,
		OnAccountPaise: r.onAccount, OrderID: r.orderID, FromOrderID: r.fromOrderID, By: r.createdBy, Actor: actor, At: r.createdAt, ReceivedOn: r.receivedOn}
}

// HoldEarmark moves a pending receipt to held (the order accepted it as its token) and reports whether it moved;
// any other state is left as it is. It records [TokenHeld].
func (r *Receipt) HoldEarmark(now time.Time) bool {
	if r.earmark != EarmarkPending {
		return false
	}
	r.earmark = EarmarkHeld
	r.version++
	r.recordEvent(TokenHeld{ReceiptID: r.id, TenantID: r.tenantID, OrderID: r.orderID, At: now.UTC()})
	return true
}

// ReleaseEarmark moves a pending or held receipt to released with the reason (its money is the customer's credit
// again) and reports whether it moved. A reason outside the set is [ErrInvalid] and changes nothing, so a bad reason
// is never mistaken for "already moved"; a receipt in any other state answers (false, nil). It records
// [TokenReleased].
func (r *Receipt) ReleaseEarmark(reason ReleaseReason, now time.Time) (bool, error) {
	if !reason.IsValid() {
		return false, fmt.Errorf("%w: release reason %q", ErrInvalid, reason)
	}
	if r.earmark != EarmarkPending && r.earmark != EarmarkHeld {
		return false, nil
	}
	r.earmark, r.earmarkReason = EarmarkReleased, reason
	r.version++
	r.recordEvent(TokenReleased{ReceiptID: r.id, TenantID: r.tenantID, OrderID: r.orderID, Reason: reason, At: now.UTC()})
	return true, nil
}

// ApplyEarmark sets a held receipt against what its order's invoice owes (owedPaise; a negative or zero amount
// takes nothing): it takes min(on account, max(0, owed)) off on account, moves to applied and returns the amount
// taken. A receipt not held changes nothing: (0, false). It records [TokenApplied].
func (r *Receipt) ApplyEarmark(owedPaise int64, now time.Time) (int64, bool) {
	if r.earmark != EarmarkHeld {
		return 0, false
	}
	take := min(r.onAccount, max(0, owedPaise))
	r.onAccount -= take
	r.earmark = EarmarkApplied
	r.version++
	r.recordEvent(TokenApplied{ReceiptID: r.id, TenantID: r.tenantID, OrderID: r.orderID, AppliedPaise: take, At: now.UTC()})
	return take, true
}

// Credit is what the receipt holds to apply or refund, without moving it: its money on account, or
// [creditapplication.ErrSourceNotCredit] when it is cancelled, pending or held for an order ([holdsNoCredit]). A
// writer reads it under the row lock to check its lines before [Receipt.UseCredit] moves anything.
func (r *Receipt) Credit() (int64, error) {
	if err := holdsNoCredit(r); err != nil {
		return 0, err
	}
	return r.onAccount, nil
}

// holdsNoCredit is [creditapplication.ErrSourceNotCredit] for a cancelled, pending or held receipt, else nil. Pure.
func holdsNoCredit(r *Receipt) error {
	switch {
	case r.cancelledAt != nil:
		return fmt.Errorf("%w: the receipt is cancelled", creditapplication.ErrSourceNotCredit)
	case r.earmark == EarmarkPending || r.earmark == EarmarkHeld:
		return fmt.Errorf("%w: the receipt is %s for an order", creditapplication.ErrSourceNotCredit, r.earmark)
	}
	return nil
}

// checkUse is the refusal of [Receipt.UseCredit] and [Receipt.Refund], or nil: a cancelled, pending or held
// receipt holds no credit ([holdsNoCredit]), a non-positive amount is [ErrInvalid], more than is on account
// [creditapplication.ErrExceedsCredit]. Pure: it changes nothing.
func checkUse(r *Receipt, amount int64) error {
	if err := holdsNoCredit(r); err != nil {
		return err
	}
	switch {
	case amount <= 0:
		return fmt.Errorf("%w: amount must be > 0", ErrInvalid)
	case amount > r.onAccount:
		return fmt.Errorf("%w: %d on account, %d asked", creditapplication.ErrExceedsCredit, r.onAccount, amount)
	}
	return nil
}

// UseCredit takes amount off what the receipt holds on account, for applications set against invoices and opening
// bills (refusals: see checkUse). It records no event: the credit application written in the same transaction is
// the fact (ADR 0083), so an event here would be a second record of it.
func (r *Receipt) UseCredit(amount int64, _ time.Time) error {
	if err := checkUse(r, amount); err != nil {
		return err
	}
	r.onAccount -= amount
	r.version++
	return nil
}

// RestoreCredit puts amount back on account when an application of this receipt is reversed. Never more than was
// received is on account or refunded ([ErrInvalid]). It records no event: the reversal written in the same
// transaction is the fact (ADR 0083).
func (r *Receipt) RestoreCredit(amount int64, _ time.Time) error {
	if amount <= 0 || r.onAccount+r.refunded+amount > r.amount {
		return fmt.Errorf("%w: %d on account and %d refunded of %d, %d given back", ErrInvalid, r.onAccount, r.refunded, r.amount, amount)
	}
	r.onAccount += amount
	r.version++
	return nil
}

// Refund moves amount of the money on account to refunded (an advance refund paid back to the customer), with the
// refusals of [Receipt.UseCredit]. It records no event: the advance refund written in the same transaction is the
// fact (ADR 0083).
func (r *Receipt) Refund(amount int64, _ time.Time) error {
	if err := checkUse(r, amount); err != nil {
		return err
	}
	r.onAccount -= amount
	r.refunded += amount
	r.version++
	return nil
}

// RestoreRefund moves amount of the refunded money back on account when an advance refund is reversed; more than
// was refunded is [ErrInvalid]. It records no event: the reversing row is the fact (ADR 0083).
func (r *Receipt) RestoreRefund(amount int64, _ time.Time) error {
	if amount <= 0 || amount > r.refunded {
		return fmt.Errorf("%w: %d refunded, %d given back", ErrInvalid, r.refunded, amount)
	}
	r.refunded -= amount
	r.onAccount += amount
	r.version++
	return nil
}

// OrderChoice is what the person who cancels a token receipt chose for the order it is earmarked to (spec "Cancelling
// with money on it": one step, the person decides, nothing silent). The order's own step applies it, by the receipt's
// cancelled event, in its own transaction.
type OrderChoice string

// The closed set. "" is no choice: a receipt of no order, or one whose order has no choice left (its token applied to
// the invoice, or the order past packed).
const (
	OrderNoChoice        OrderChoice = ""
	OrderBackToQuotation OrderChoice = "back_to_quotation"
	OrderKeep            OrderChoice = "keep"
	OrderCancel          OrderChoice = "cancel_order"
)

// IsValid reports whether c is in the closed set ("" included).
func (c OrderChoice) IsValid() bool {
	switch c {
	case OrderNoChoice, OrderBackToQuotation, OrderKeep, OrderCancel:
		return true
	}
	return false
}

// ForOrder is a cancel's word to the receipt's order: the person's choice and, for cancel_order, the order cancel's
// money choice (order.MoneyChoice), its refund instruction, and MoneySeenPaise, the money on the order besides this
// receipt that the person was asked about (the order's step refuses the cancel when it has changed, F3a). OrderStateSeen
// is the order's state the choice was made on, with a choice only: the order's step records the choice failed (moved
// on) when the order has since moved in a way that changes what the choice means. It is no receipt state: it travels
// in [Cancelled].
type ForOrder struct {
	Choice         OrderChoice
	Money          order.MoneyChoice
	Refund         *order.RefundInstruction
	MoneySeenPaise int64
	OrderStateSeen order.State
}

// check refuses a word the receipt's order cannot take: a choice outside the set, a choice for a receipt of no order, an
// order state seen without a choice or outside the set, money fields with any choice but cancel_order, a money choice
// outside the set, a refund instruction without the choice to refund.
func (f ForOrder) check(orderID string) error {
	switch {
	case !f.Choice.IsValid():
		return fmt.Errorf("%w: order choice %q", ErrInvalid, f.Choice)
	case f.Choice != OrderNoChoice && orderID == "":
		return fmt.Errorf("%w: the receipt is earmarked to no order", ErrInvalid)
	case f.Choice == OrderNoChoice && f.OrderStateSeen != "":
		return fmt.Errorf("%w: an order state seen goes with a choice", ErrInvalid)
	case f.OrderStateSeen != "" && !f.OrderStateSeen.IsValid():
		return fmt.Errorf("%w: order state seen %q", ErrInvalid, f.OrderStateSeen)
	case f.Choice != OrderCancel && (f.Money != "" || f.Refund != nil || f.MoneySeenPaise != 0):
		return fmt.Errorf("%w: money goes with the choice to cancel the order only", ErrInvalid)
	case f.Money != "" && !f.Money.IsValid():
		return fmt.Errorf("%w: money choice %q", ErrInvalid, f.Money)
	case (f.Refund != nil) != (f.Money == order.MoneyRefund):
		return fmt.Errorf("%w: a refund instruction goes with, and only with, the choice to refund", ErrInvalid)
	}
	return nil
}

// Cancel marks a receipt entered by mistake cancelled: it keeps its number, and its money no longer counts. The
// checks run in this order: already cancelled ([ErrAlreadyCancelled]); still pending for its order
// ([ErrEarmarkPending]); partly refunded ([ErrRefunded]); partly applied ([ErrInvalid], reverse the applications
// first); then the reason (trimmed, 1 to [MaxCancelReasonChars] characters), the author (a member, or LeadKart's
// operator person inside the company's operator scope, ADR 0080, exactly one), the actor (the membership the order's
// step moves the order with: an operator's session membership, F8) and the word to the order ([ForOrder]). A held
// receipt is released first (reason receipt_cancelled, F23). It records [TokenReleased] for that and [Cancelled].
func (r *Receipt) Cancel(reason string, by creditapplication.Author, actor memberid.ID, forOrder ForOrder, now time.Time) error {
	if err := checkCancellable(r); err != nil {
		return err
	}
	if r.onAccount != r.amount {
		return fmt.Errorf("%w: %d of %d is applied: reverse its applications first", ErrInvalid, r.amount-r.onAccount, r.amount)
	}
	reason, err := fieldcheck.Text(ErrInvalid, "reason", reason, MaxCancelReasonChars, false)
	if err != nil {
		return err
	}
	if err := by.Check(ErrInvalid); err != nil {
		return err
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", actor.String()); err != nil {
		return err
	}
	if err := forOrder.check(r.orderID); err != nil {
		return err
	}
	_, _ = r.ReleaseEarmark(ReleaseReceiptCancelled, now) // a held receipt moves; the reason is in the set
	at := now.UTC()
	r.cancelledAt, r.cancelReason, r.cancelledBy = &at, reason, by
	r.cancelRequest = &CancelRequest{Actor: actor, ForOrder: forOrder.clone(), RequestedAt: at}
	r.version++
	r.recordEvent(Cancelled{ReceiptID: r.id, TenantID: r.tenantID, CustomerLeadID: r.customerLeadID, OrderID: r.orderID, AmountPaise: r.amount,
		Reason: reason, By: by, Actor: actor, ForOrder: forOrder, At: at})
	return nil
}

// CheckTransferCancel is the cancel rule of an order_transfer receipt (T10 ruling, the late bounce): the cancelled
// order's money kept as an advance is cancelled only to undo a cheque of that order the bank returned after the
// settlement wrote it, so returnedPaise (the cheque money returned on [Receipt.FromOrderID] since this receipt was
// written) of 0 is [ErrTransferNotReturned]: the cancel would take the advance away while the order's transfer_out
// stands. The receipt is cancelled whole; when less came back than it holds, the person decides (the ruling). Any
// other receipt: nil.
func (r *Receipt) CheckTransferCancel(returnedPaise int64) error {
	if r.method != payment.MethodOrderTransfer || returnedPaise > 0 {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrTransferNotReturned, r.id)
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID             ID
	TenantID       tenancy.ID
	NumberSeq      int64
	CustomerLeadID string
	AmountPaise    int64
	Method         payment.Method
	FromOrderID    string
	Reference      string
	ReceivedOn     time.Time
	Notes          string
	OnAccountPaise int64
	RefundedPaise  int64
	OrderID        string
	Earmark        Earmark
	EarmarkReason  ReleaseReason
	Version        int64
	CreatedAt      time.Time
	CreatedBy      creditapplication.Author
	// TokenRequestedAt is when the token request was last sent, nil when never sent again.
	TokenRequestedAt *time.Time
	// CancelledAt is nil while the receipt stands; CancelReason and CancelledBy are set with it.
	CancelledAt  *time.Time
	CancelReason string
	CancelledBy  creditapplication.Author
	// CancelRequest is set with CancelledAt.
	CancelRequest *CancelRequest
	Parties       invoice.Parties
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *Receipt {
	return &Receipt{id: s.ID, tenantID: s.TenantID, numberSeq: s.NumberSeq, customerLeadID: s.CustomerLeadID, amount: s.AmountPaise,
		method: s.Method, fromOrderID: s.FromOrderID, reference: s.Reference, receivedOn: s.ReceivedOn, notes: s.Notes,
		onAccount: s.OnAccountPaise, refunded: s.RefundedPaise, orderID: s.OrderID, earmark: s.Earmark, earmarkReason: s.EarmarkReason,
		version: s.Version, createdAt: s.CreatedAt, createdBy: s.CreatedBy, tokenRequestedAt: copyTime(s.TokenRequestedAt), cancelledAt: copyTime(s.CancelledAt),
		cancelReason: s.CancelReason, cancelledBy: s.CancelledBy, cancelRequest: s.CancelRequest.clone(),
		parties: s.Parties}
}

func copyTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	c := *t
	return &c
}

// Parties returns the company and the customer as the receipt was issued.
func (r *Receipt) Parties() invoice.Parties { return r.parties }

// Version is the optimistic-concurrency token.
func (r *Receipt) Version() int64 { return r.version }

// ID returns the primary key.
func (r *Receipt) ID() ID { return r.id }

// TenantID returns the owning company.
func (r *Receipt) TenantID() tenancy.ID { return r.tenantID }

// NumberSeq returns the receipt's place in the company's RCT series.
func (r *Receipt) NumberSeq() int64 { return r.numberSeq }

// Number returns the display number, RCT-0007.
func (r *Receipt) Number() string {
	return documentnumber.Format(documentnumber.KindReceipt, r.numberSeq)
}

// CustomerLeadID returns the CRM lead who paid.
func (r *Receipt) CustomerLeadID() string { return r.customerLeadID }

// AmountPaise returns the money received.
func (r *Receipt) AmountPaise() int64 { return r.amount }

// Method returns how the money moved.
func (r *Receipt) Method() payment.Method { return r.method }

// FromOrderID returns the cancelled order a transfer's money came from, or "".
func (r *Receipt) FromOrderID() string { return r.fromOrderID }

// Reference returns the bank reference (or a transfer's source order number), or "".
func (r *Receipt) Reference() string { return r.reference }

// ReceivedOn returns the day the money was received.
func (r *Receipt) ReceivedOn() time.Time { return r.receivedOn }

// Notes returns the free-form note.
func (r *Receipt) Notes() string { return r.notes }

// OnAccountPaise returns the money not yet set against a bill.
func (r *Receipt) OnAccountPaise() int64 { return r.onAccount }

// RefundedPaise returns the money paid back to the customer.
func (r *Receipt) RefundedPaise() int64 { return r.refunded }

// OrderID returns the order the receipt is earmarked to, or "".
func (r *Receipt) OrderID() string { return r.orderID }

// Earmark returns where the receipt stands with its order.
func (r *Receipt) Earmark() Earmark { return r.earmark }

// EarmarkReason returns why a released earmark let go of its order, or "".
func (r *Receipt) EarmarkReason() ReleaseReason { return r.earmarkReason }

// CreatedAt returns when the receipt was recorded.
func (r *Receipt) CreatedAt() time.Time { return r.createdAt }

// CreatedBy is who recorded it: the member, or LeadKart's operator person inside the company's operator scope. Exactly one;
// the session membership an operator's write moves with is never the author.
func (r *Receipt) CreatedBy() creditapplication.Author { return r.createdBy }

// IsCancelled reports whether the receipt was cancelled.
func (r *Receipt) IsCancelled() bool { return r.cancelledAt != nil }

// CancelledAt returns when the receipt was cancelled, or nil.
func (r *Receipt) CancelledAt() *time.Time { return copyTime(r.cancelledAt) }

// CancelReason returns why it was cancelled, or "".
func (r *Receipt) CancelReason() string { return r.cancelReason }

// CancelledBy returns who cancelled it (zero while it stands).
func (r *Receipt) CancelledBy() creditapplication.Author { return r.cancelledBy }

// PullEvents drains the recorded domain events.
func (r *Receipt) PullEvents() []Event {
	out := r.events
	r.events = nil
	return out
}

func (r *Receipt) recordEvent(e Event) { r.events = append(r.events, e) }

// CancelOffer is what cancelling the receipt offers now: Refusal is the receipt's own refusal of a cancel, the first
// met (nil when it may be cancelled), and OrderChoices what the person may choose for its order ([OrderChoicesFor]).
type CancelOffer struct {
	Refusal      error
	OrderChoices []OrderChoice
}

// OfferCancel is the one rule of what a receipt's cancel accepts, run by the cancel command and the receipt read: the
// receipt's refusals in [Receipt.Cancel]'s order (cancelled, pending, refunded), an order_transfer no cheque return
// undoes ([Receipt.CheckTransferCancel]; returnedPaise is what came back on its order since it was written), then the
// choices for the order o (nil for none). A refused receipt offers no choice.
func (r *Receipt) OfferCancel(o *order.Order, returnedPaise int64) CancelOffer {
	if err := checkCancellable(r); err != nil {
		return CancelOffer{Refusal: err}
	}
	if err := r.CheckTransferCancel(returnedPaise); err != nil {
		return CancelOffer{Refusal: err}
	}
	choices, _ := OrderChoicesFor(r, o)
	return CancelOffer{OrderChoices: choices}
}

// checkCancellable is the first refusals of [Receipt.Cancel]: already cancelled, still pending, refunded.
func checkCancellable(r *Receipt) error {
	switch {
	case r.cancelledAt != nil:
		return fmt.Errorf("%w: %s", ErrAlreadyCancelled, r.id)
	case r.earmark == EarmarkPending:
		return fmt.Errorf("%w: %s", ErrEarmarkPending, r.id)
	case r.refunded > 0:
		return fmt.Errorf("%w: %d of %d paid back", ErrRefunded, r.refunded, r.amount)
	}
	return nil
}

// OrderChoicesFor is what the person may choose for the order of receipt r (o: its order, nil for none), the spec's table
// (F10): a held token whose order still takes it as its token offers back_to_quotation and cancel_order on a token_paid
// order, and keep too on a confirmed or packed one; any other receipt offers none (a receipt of no order, released, or
// applied, or a held token whose order is past packed: its cancel releases it). earmarked says whether the receipt still
// names its order as its token (held or applied): a choice there is refused as the order's state (409), elsewhere as
// the field (422).
func OrderChoicesFor(r *Receipt, o *order.Order) (choices []OrderChoice, earmarked bool) {
	switch r.Earmark() {
	case EarmarkApplied:
		return nil, true
	case EarmarkHeld:
	default:
		return nil, false
	}
	if o == nil {
		return nil, true
	}
	if ref, ok := o.TokenRef(); !ok || ref != (order.TokenRef{Kind: order.TokenReceipt, ID: r.ID().String()}) {
		return nil, true
	}
	switch o.State() {
	case order.StateTokenPaid:
		return []OrderChoice{OrderBackToQuotation, OrderCancel}, true
	case order.StateConfirmed, order.StatePacked:
		return []OrderChoice{OrderKeep, OrderBackToQuotation, OrderCancel}, true
	}
	return nil, true
}

// CancelRequest is what a cancel sent to the receipt's order, kept with the cancel: the word to the order, the actor its
// step moves the order with, and when the request was last sent (the cancel's moment, or a retry's: the stall clock).
type CancelRequest struct {
	Actor       memberid.ID
	ForOrder    ForOrder
	RequestedAt time.Time
}

func (c *CancelRequest) clone() *CancelRequest {
	if c == nil {
		return nil
	}
	out := *c
	out.ForOrder = c.ForOrder.clone()
	return &out
}

func (f ForOrder) clone() ForOrder {
	if f.Refund != nil {
		refund := *f.Refund
		f.Refund = &refund
	}
	return f
}

// CancelRequest returns the cancel's request to the order; false for a receipt that was not cancelled.
func (r *Receipt) CancelRequest() (CancelRequest, bool) {
	if r.cancelRequest == nil {
		return CancelRequest{}, false
	}
	return *r.cancelRequest.clone(), true
}

// ResendCancel sends the cancel's word to the order again ("Try again" of a cancel the order has not answered, ADR 0086
// section 5): the same [Cancelled], from what the cancel kept, the stall clock restarted at now. The order's step is
// idempotent by receipt (its outcome is written once), so a late first answer and this one apply once. A receipt that was
// not cancelled, or has no order, is [ErrNotPending].
func (r *Receipt) ResendCancel(now time.Time) error {
	if r.cancelRequest == nil || r.cancelledAt == nil || r.orderID == "" {
		return ErrNotPending
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now is required", ErrInvalid)
	}
	r.cancelRequest.RequestedAt = now.UTC()
	r.version++
	r.recordEvent(Cancelled{ReceiptID: r.id, TenantID: r.tenantID, CustomerLeadID: r.customerLeadID, OrderID: r.orderID, AmountPaise: r.amount,
		Reason: r.cancelReason, By: r.cancelledBy, Actor: r.cancelRequest.Actor, ForOrder: r.cancelRequest.ForOrder.clone(), At: *r.cancelledAt})
	return nil
}

// ErrNotPending — the receipt is not waiting for its order's answer, so there is no token request to send again.
var ErrNotPending = errors.New("receipt: not pending")

// PendingSince is when the receipt's request to its order was last sent: recorded, or the last "Try again". The stall clock
// of a pending receipt.
func (r *Receipt) PendingSince() time.Time {
	if r.tokenRequestedAt != nil {
		return *r.tokenRequestedAt
	}
	return r.createdAt
}

// TokenRequestedAt returns when the token request was last sent again, nil when it never was.
func (r *Receipt) TokenRequestedAt() *time.Time { return copyTime(r.tokenRequestedAt) }

// HeldSince is when a held token began to wait for its order's invoice step: the later of the invoice's issue and the last
// request ([Receipt.PendingSince], which a [Receipt.RestartApplication] moves). The stall clock of a held token.
func HeldSince(invoicedAt, pendingSince time.Time) time.Time {
	if pendingSince.After(invoicedAt) {
		return pendingSince
	}
	return invoicedAt
}

// RestartApplication restarts the stall clock of a held token whose order's invoice has not applied it ("Try again" of the
// invoice's money step, ADR 0086 section 5). It records [TokenApplicationRetried], an intra-module fact with no integration event: the command runs the step itself, which applies what is held
// once, however often it is asked. A receipt that is not held, or has no order, is [ErrNotPending].
func (r *Receipt) RestartApplication(now time.Time) error {
	if r.earmark != EarmarkHeld || r.orderID == "" {
		return ErrNotPending
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now is required", ErrInvalid)
	}
	at := now.UTC()
	r.tokenRequestedAt = &at
	r.version++
	r.recordEvent(TokenApplicationRetried{ReceiptID: r.id, TenantID: r.tenantID, OrderID: r.orderID, At: at})
	return nil
}

// ResendToken sends the receipt's request to its order again ("Try again" of a token the order has not answered, ADR 0086
// section 5): the same [Recorded], with actor, the person trying again, as the member the order's steps move with, and the
// stall clock restarted at now. The order answers a receipt it already decided from its ledger, so the token is accepted or
// refused once. A receipt that is not pending is [ErrNotPending].
func (r *Receipt) ResendToken(actor memberid.ID, now time.Time) error {
	if r.earmark != EarmarkPending {
		return ErrNotPending
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", actor.String()); err != nil {
		return err
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now is required", ErrInvalid)
	}
	at := now.UTC()
	r.tokenRequestedAt = &at
	r.version++
	r.recordEvent(r.recordedEvent(actor))
	return nil
}
