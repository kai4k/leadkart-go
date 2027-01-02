package command

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/impersonationrefusal"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// ErrInvoiceNotFound is a write-off on an order that has no invoice yet: nothing is owed. Map to
// 409 no_invoice.
var ErrInvoiceNotFound = errors.New("orders: the order has no invoice")

// ErrWriteOffOutlived is an approval of a write-off request whose amount is no longer outstanding (a
// payment or a credit note came in while it waited). The request is superseded in the same
// decision, so it leaves every decide box; nothing is written off. Map to 409 write_off_outlived.
var ErrWriteOffOutlived = errors.New("orders: the balance the write-off was asked against is no longer outstanding; the request is closed")

// BalanceReader answers what an order's invoice still owes (the receivables projection's
// outstanding), read through the transaction on ctx after the caller took the customer's money lock. An order
// with no invoice answers [ErrInvoiceNotFound].
type BalanceReader interface {
	Outstanding(ctx context.Context, tenantID tenancy.ID, orderID order.ID) (invoiceID string, outstandingPaise int64, err error)
}

// Caller is who is acting (the approval domain's decide rule shape, shared with the approval reads).
type Caller = approval.Caller

// stampedRank is the rank written on a request: a missing claim is the most junior.
func stampedRank(rank *int) int {
	if rank == nil {
		return math.MaxInt16
	}
	return *rank
}

// ----- RequestDiscountApproval ----------------------------------------------------

// RequestDiscountApprovalCommand asks for the quotation's current discount to be allowed.
type RequestDiscountApprovalCommand struct {
	TenantID    tenancy.ID
	QuotationID quotation.ID
	Requester   Caller
	Reason      string
}

// RequestDiscountApprovalHandler raises a discount request on the quotation's tip revision.
type RequestDiscountApprovalHandler struct {
	uow        pg.UnitOfWork
	quotations quotation.Repository
	approvals  approval.Repository
	policy     PolicyReader
	now        func() time.Time
	newID      func() approval.ID
}

// NewRequestDiscountApprovalHandler wires the handler.
func NewRequestDiscountApprovalHandler(uow pg.UnitOfWork, quotations quotation.Repository, approvals approval.Repository, policy PolicyReader, now func() time.Time, newID func() approval.ID) RequestDiscountApprovalHandler {
	if uow == nil || quotations == nil || approvals == nil || policy == nil || newID == nil {
		panic("command: NewRequestDiscountApprovalHandler uow, quotations, approvals, policy and newID required")
	}
	if now == nil {
		panic("NewRequestDiscountApprovalHandler requires a clock")
	}
	return RequestDiscountApprovalHandler{uow: uow, quotations: quotations, approvals: approvals, policy: policy, now: now, newID: newID}
}

// Handle raises the request under the quotation's row lock (a revise or a conversion queues behind
// it). A discount within the requester's own limit is [approval.ErrWithinLimit]; a second pending
// request is [approval.ErrAlreadyPending]; a closed quotation is [quotation.ErrInvalidTransition].
func (h RequestDiscountApprovalHandler) Handle(ctx context.Context, cmd RequestDiscountApprovalCommand) (approval.ID, error) {
	if cmd.Requester.Impersonating {
		return "", fmt.Errorf("orders request_discount_approval: %w", impersonationrefusal.Err)
	}
	id := h.newID()
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		var (
			tip     quotation.Revision
			subject approval.Subject
		)
		if err := h.quotations.UpdateByID(ctx, cmd.TenantID, cmd.QuotationID, func(q *quotation.Quotation) (bool, error) {
			if q.State() != quotation.StateDraft {
				return false, fmt.Errorf("%w: quotation is %s", quotation.ErrInvalidTransition, q.State())
			}
			tip = q.CurrentRevision()
			subject = approval.Subject{
				QuotationID: q.ID().String(), RevisionNumber: tip.Number,
				Ref:            documentnumber.Format(documentnumber.KindQuotation, q.NumberSeq()),
				CustomerLeadID: q.CustomerLeadID().String(),
			}
			return false, nil
		}); err != nil {
			return err
		}
		approved, err := h.approvals.ExistsApprovedForRevision(ctx, cmd.TenantID, cmd.QuotationID.String(), tip.Number)
		if err != nil {
			return fmt.Errorf("read approval: %w", err)
		}
		if approved {
			return approval.ErrAlreadyApproved
		}
		p, err := h.policy.ReadPolicy(ctx, cmd.TenantID)
		if err != nil {
			return fmt.Errorf("read policy: %w", err)
		}
		// policy-reads: approvals.discount_limit_bps.default approvals.discount_limit_bps.team_lead approvals.discount_limit_bps.manager approvals.discount_limit_bps.senior_manager
		most, limit := int64(quotation.MaxDiscountBps(tip.Items)), int64(p.Policy.DiscountLimitBps(cmd.Requester.Rank))
		// Above the company's rules as they are now (the switch off, or above the cap) nobody may
		// decide it (the Administrator limit is the cap): refuse rather than raise a request that
		// would wait forever (APR-M3).
		if most > limit {
			// policy-reads: pricing.discount_enabled pricing.discount_max_bps
			if err := quotation.CheckDiscountPolicy(tip.Items, p.Policy.Pricing.DiscountEnabled, p.Policy.Pricing.DiscountMaxBps); err != nil {
				return err
			}
		}
		r, err := approval.New(approval.NewInput{
			ID: id, TenantID: cmd.TenantID, Kind: approval.KindDiscount,
			Subject:        subject,
			RequestedValue: most,
			LimitAtRequest: limit,
			Requester:      cmd.Requester.MembershipID, RequesterRank: stampedRank(cmd.Requester.Rank),
			Reason: cmd.Reason, Now: h.now().UTC(),
		})
		if err != nil {
			return err
		}
		return h.approvals.Add(ctx, r)
	})
	if err != nil {
		return "", fmt.Errorf("orders request_discount_approval: %w", err)
	}
	return id, nil
}

// ----- PostWriteOff ---------------------------------------------------------------

// PostWriteOffCommand writes off part or all of an order's unpaid balance.
type PostWriteOffCommand struct {
	TenantID    tenancy.ID
	OrderID     order.ID
	AmountPaise int64
	Reason      string
	PostedBy    Caller
}

// PostWriteOffResult says what happened: the write-off posted (within the caller's limit) or a
// request went up for approval.
type PostWriteOffResult struct {
	ID     string
	Posted bool
}

// PostWriteOffHandler posts a write-off or raises its approval request.
type PostWriteOffHandler struct {
	uow       pg.UnitOfWork
	money     MoneyLocker
	orders    order.Repository
	writeOffs writeoff.Repository
	approvals approval.Repository
	balances  BalanceReader
	numbers   documentnumber.Allocator
	policy    PolicyReader
	now       func() time.Time
	newWOID   func() writeoff.ID
	newReqID  func() approval.ID
}

// NewPostWriteOffHandler wires the handler.
func NewPostWriteOffHandler(
	uow pg.UnitOfWork, money MoneyLocker, orders order.Repository, writeOffs writeoff.Repository, approvals approval.Repository,
	balances BalanceReader, numbers documentnumber.Allocator, policy PolicyReader, now func() time.Time,
	newWOID func() writeoff.ID, newReqID func() approval.ID,
) PostWriteOffHandler {
	if uow == nil || money == nil || orders == nil || writeOffs == nil || approvals == nil || balances == nil || numbers == nil || policy == nil || newWOID == nil || newReqID == nil {
		panic("command: NewPostWriteOffHandler: every dependency is required")
	}
	if now == nil {
		panic("NewPostWriteOffHandler requires a clock")
	}
	return PostWriteOffHandler{uow: uow, money: money, orders: orders, writeOffs: writeOffs, approvals: approvals, balances: balances, numbers: numbers, policy: policy, now: now, newWOID: newWOID, newReqID: newReqID}
}

// Handle checks the amount against the outstanding balance under the customer's money lock, then posts it
// when the caller's limit covers it, else raises a request the approver's transaction will post.
func (h PostWriteOffHandler) Handle(ctx context.Context, cmd PostWriteOffCommand) (PostWriteOffResult, error) {
	if cmd.PostedBy.Impersonating {
		return PostWriteOffResult{}, fmt.Errorf("orders post_write_off: %w", impersonationrefusal.Err)
	}
	if _, err := writeoff.CleanReason(cmd.Reason); err != nil {
		return PostWriteOffResult{}, fmt.Errorf("orders post_write_off: %w", err)
	}
	var out PostWriteOffResult
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		subject, err := lockedOutstanding(ctx, h.money, h.orders, h.balances, cmd.TenantID, cmd.OrderID, cmd.AmountPaise)
		if err != nil {
			return err
		}
		invoiceID := subject.InvoiceID
		p, err := h.policy.ReadPolicy(ctx, cmd.TenantID)
		if err != nil {
			return fmt.Errorf("read policy: %w", err)
		}
		// policy-reads: approvals.write_off_limit_paise.default approvals.write_off_limit_paise.team_lead approvals.write_off_limit_paise.manager approvals.write_off_limit_paise.senior_manager
		limit := p.Policy.WriteOffLimit(cmd.PostedBy.Rank)
		now := h.now().UTC()
		if limit.Covers(cmd.AmountPaise) {
			w, err := postWriteOff(ctx, h.numbers, h.writeOffs, writeoff.NewInput{
				ID: h.newWOID(), TenantID: cmd.TenantID, OrderID: cmd.OrderID.String(), InvoiceID: invoiceID,
				AmountPaise: cmd.AmountPaise, Reason: cmd.Reason, IssuedBy: cmd.PostedBy.MembershipID, IssuedAt: now,
			})
			if err != nil {
				return err
			}
			out = PostWriteOffResult{ID: w.ID().String(), Posted: true}
			return nil
		}
		r, err := approval.New(approval.NewInput{
			ID: h.newReqID(), TenantID: cmd.TenantID, Kind: approval.KindWriteOff,
			Subject:        subject,
			RequestedValue: cmd.AmountPaise, LimitAtRequest: limit.Paise,
			Requester: cmd.PostedBy.MembershipID, RequesterRank: stampedRank(cmd.PostedBy.Rank),
			Reason: cmd.Reason, Now: now,
		})
		if err != nil {
			return err
		}
		if err := h.approvals.Add(ctx, r); err != nil {
			return err
		}
		out = PostWriteOffResult{ID: r.ID().String()}
		return nil
	})
	if err != nil {
		return PostWriteOffResult{}, fmt.Errorf("orders post_write_off: %w", err)
	}
	return out, nil
}

// ----- ReverseWriteOff ------------------------------------------------------------

// ReverseWriteOffCommand takes back a write-off posted by mistake.
type ReverseWriteOffCommand struct {
	TenantID   tenancy.ID
	OrderID    order.ID
	WriteOffID writeoff.ID
	Reason     string
	By         Caller
}

// ReverseWriteOffHandler adds the reversing row under the customer's money lock, so the invoice owes the amount again.
type ReverseWriteOffHandler struct {
	uow       pg.UnitOfWork
	money     MoneyLocker
	orders    order.Repository
	writeOffs writeoff.Repository
	numbers   documentnumber.Allocator
	now       func() time.Time
	newID     func() writeoff.ID
}

// NewReverseWriteOffHandler wires the handler.
func NewReverseWriteOffHandler(uow pg.UnitOfWork, money MoneyLocker, orders order.Repository, writeOffs writeoff.Repository,
	numbers documentnumber.Allocator, now func() time.Time, newID func() writeoff.ID) ReverseWriteOffHandler {
	if uow == nil || money == nil || orders == nil || writeOffs == nil || numbers == nil || now == nil || newID == nil {
		panic("command: NewReverseWriteOffHandler: every dependency is required")
	}
	return ReverseWriteOffHandler{uow: uow, money: money, orders: orders, writeOffs: writeOffs, numbers: numbers, now: now, newID: newID}
}

// Handle reverses the write-off and names the reversing row. A write-off of another order is writeoff.ErrNotFound; a
// second reversal is writeoff.ErrAlreadyReversed, with the unique key on reverses_id as the backstop.
func (h ReverseWriteOffHandler) Handle(ctx context.Context, cmd ReverseWriteOffCommand) (writeoff.ID, error) {
	if cmd.By.Impersonating {
		return "", fmt.Errorf("orders reverse_write_off: %w", impersonationrefusal.Err)
	}
	var id writeoff.ID
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		o, err := h.orders.GetByID(ctx, cmd.TenantID, cmd.OrderID)
		if err != nil {
			return fmt.Errorf("read order: %w", err)
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, o.CustomerLeadID().String()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		of, err := h.writeOffs.GetByID(ctx, cmd.TenantID, cmd.WriteOffID)
		if err != nil {
			return err
		}
		if of.OrderID() != cmd.OrderID.String() {
			return writeoff.ErrNotFound
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, documentnumber.KindWriteOff)
		if err != nil {
			return fmt.Errorf("allocate number: %w", err)
		}
		reversal, err := writeoff.NewReversal(of, writeoff.ReversalInput{
			ID: h.newID(), NumberSeq: seq, Reason: cmd.Reason, By: cmd.By.MembershipID, At: h.now().UTC(),
		})
		if err != nil {
			return err
		}
		id = reversal.ID()
		return h.writeOffs.Add(ctx, reversal)
	})
	if err != nil {
		return "", fmt.Errorf("orders reverse_write_off: %w", err)
	}
	return id, nil
}

// lockedOutstanding reads the order unlocked (its number and customer never change), takes the customer's money lock
// (every payment, credit note and write-off of the customer queues there; the order's row is never locked) and checks
// amount against what its invoice still owes. An order with an invoice whose receivable has not opened yet answers
// [receivable.ErrOpening], not [ErrInvoiceNotFound]. It answers the write-off's subject: the order, its invoice, number and
// customer.
func lockedOutstanding(ctx context.Context, money MoneyLocker, orders order.Repository, balances BalanceReader, tid tenancy.ID, oid order.ID, amount int64) (approval.Subject, error) {
	o, err := orders.GetByID(ctx, tid, oid)
	if err != nil {
		return approval.Subject{}, fmt.Errorf("read order: %w", err)
	}
	subject := approval.Subject{
		OrderID:        o.ID().String(),
		Ref:            documentnumber.Format(documentnumber.KindSalesOrder, o.NumberSeq()),
		CustomerLeadID: o.CustomerLeadID().String(),
	}
	if err := money.LockMoney(ctx, tid, subject.CustomerLeadID); err != nil {
		return approval.Subject{}, fmt.Errorf("lock the customer's money: %w", err)
	}
	invoiceID, outstanding, err := balances.Outstanding(ctx, tid, oid)
	if err != nil {
		if errors.Is(err, ErrInvoiceNotFound) && o.InvoiceID() != "" {
			return approval.Subject{}, receivable.ErrOpening // issued, its receivable not open yet (F4)
		}
		return approval.Subject{}, err
	}
	if err := writeoff.CheckWithinOutstanding(outstanding, amount); err != nil {
		return approval.Subject{}, err
	}
	subject.InvoiceID = invoiceID
	return subject, nil
}

// postWriteOff posts one write-off; the caller holds the customer's money lock, so the count it checks is final.
func postWriteOff(ctx context.Context, numbers documentnumber.Allocator, writeOffs writeoff.Repository, in writeoff.NewInput) (*writeoff.WriteOff, error) {
	existing, err := writeOffs.CountByOrder(ctx, in.TenantID, in.OrderID)
	if err != nil {
		return nil, fmt.Errorf("count write-offs: %w", err)
	}
	if err := writeoff.CheckCount(existing); err != nil {
		return nil, err
	}
	seq, err := numbers.Allocate(ctx, in.TenantID, documentnumber.KindWriteOff)
	if err != nil {
		return nil, fmt.Errorf("allocate number: %w", err)
	}
	in.NumberSeq = seq
	w, err := writeoff.New(in)
	if err != nil {
		return nil, err
	}
	if err := writeOffs.Add(ctx, w); err != nil {
		return nil, fmt.Errorf("add write-off: %w", err)
	}
	return w, nil
}

// ----- Decide ---------------------------------------------------------------------

// DecideAction is what the decider does.
type DecideAction string

// The actions.
const (
	ActionApprove  DecideAction = "approve"
	ActionReject   DecideAction = "reject"
	ActionWithdraw DecideAction = "withdraw"
)

// DecideApprovalCommand approves, rejects or withdraws a request.
type DecideApprovalCommand struct {
	TenantID  tenancy.ID
	RequestID approval.ID
	Action    DecideAction
	Reason    string // required to reject; an optional note on approve
	Caller    Caller
}

// DecideApprovalHandler runs a decision. Approving a write-off posts it in the same transaction, under the
// customer's money lock (the approval row, then the money lock: R1), against the balance still outstanding.
type DecideApprovalHandler struct {
	uow       pg.UnitOfWork
	money     MoneyLocker
	approvals approval.Repository
	team      TeamReader
	policy    PolicyReader
	orders    order.Repository
	writeOffs writeoff.Repository
	balances  BalanceReader
	numbers   documentnumber.Allocator
	now       func() time.Time
	newWOID   func() writeoff.ID
}

// NewDecideApprovalHandler wires the handler.
func NewDecideApprovalHandler(
	uow pg.UnitOfWork, money MoneyLocker, approvals approval.Repository, team TeamReader, policy PolicyReader, orders order.Repository,
	writeOffs writeoff.Repository, balances BalanceReader, numbers documentnumber.Allocator, now func() time.Time,
	newWOID func() writeoff.ID,
) DecideApprovalHandler {
	if uow == nil || money == nil || approvals == nil || team == nil || policy == nil || orders == nil || writeOffs == nil || balances == nil || numbers == nil || newWOID == nil {
		panic("command: NewDecideApprovalHandler: every dependency is required")
	}
	if now == nil {
		panic("NewDecideApprovalHandler requires a clock")
	}
	return DecideApprovalHandler{uow: uow, money: money, approvals: approvals, team: team, policy: policy, orders: orders, writeOffs: writeOffs, balances: balances, numbers: numbers, now: now, newWOID: newWOID}
}

// Handle runs the decision. A request the caller may not see is [approval.ErrNotFound] (out of
// scope = not found); a visible one they may not decide is the rule's own refusal.
func (h DecideApprovalHandler) Handle(ctx context.Context, cmd DecideApprovalCommand) error {
	loaded, err := h.approvals.GetByID(ctx, cmd.TenantID, cmd.RequestID)
	if err != nil {
		return fmt.Errorf("orders decide_approval: %w", err)
	}
	facts, err := h.facts(ctx, cmd.TenantID, cmd.Caller, loaded)
	if err != nil {
		return fmt.Errorf("orders decide_approval: %w", err)
	}
	d := facts.Decider(loaded)
	if !loaded.MayView(d) {
		return fmt.Errorf("orders decide_approval: %w", approval.ErrNotFound)
	}
	now := h.now().UTC()
	outlived := false
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.approvals.UpdateByID(ctx, cmd.TenantID, cmd.RequestID, func(r *approval.Request) (bool, error) {
			switch cmd.Action {
			case ActionWithdraw:
				return true, r.Withdraw(cmd.Caller.MembershipID, now)
			case ActionReject:
				return true, r.Reject(d, cmd.Reason, now)
			case ActionApprove:
				err := h.approve(ctx, cmd.TenantID, r, d, cmd.Reason, now)
				// A write-off whose balance was settled while it waited outlived its reason: the
				// decider (already checked) closes it instead of leaving it pending forever.
				if r.Kind() == approval.KindWriteOff && errors.Is(err, writeoff.ErrExceedsOutstanding) {
					outlived = r.Supersede(now)
					return outlived, nil
				}
				return true, err
			}
			return false, fmt.Errorf("%w: action %q", approval.ErrInvalid, cmd.Action)
		})
	})
	if err != nil {
		return fmt.Errorf("orders decide_approval: %w", err)
	}
	if outlived {
		return fmt.Errorf("orders decide_approval: %w", ErrWriteOffOutlived)
	}
	return nil
}

func (h DecideApprovalHandler) approve(ctx context.Context, tid tenancy.ID, r *approval.Request, d approval.Decider, note string, now time.Time) error {
	if r.Kind() == approval.KindDiscount {
		return r.ApproveNoted(d, "", note, now)
	}
	if err := r.CheckDecidable(d); err != nil {
		return err
	}
	oid := order.ID(r.Subject().OrderID)
	subject, err := lockedOutstanding(ctx, h.money, h.orders, h.balances, tid, oid, r.RequestedValue())
	if err != nil {
		return err
	}
	w, err := postWriteOff(ctx, h.numbers, h.writeOffs, writeoff.NewInput{
		ID: h.newWOID(), TenantID: tid, OrderID: oid.String(), InvoiceID: subject.InvoiceID,
		AmountPaise: r.RequestedValue(), Reason: r.Reason(), ApprovalRequestID: r.ID().String(),
		IssuedBy: d.MembershipID, IssuedAt: now,
	})
	if err != nil {
		return err
	}
	return r.ApproveNoted(d, w.ID().String(), note, now)
}

// facts reads the decide facts of the caller for r: the company's policy, and the reporting tree
// below the caller only when r is someone else's and the caller is not above everyone.
func (h DecideApprovalHandler) facts(ctx context.Context, tid tenancy.ID, c Caller, r *approval.Request) (approval.DecisionFacts, error) {
	v, err := h.policy.ReadPolicy(ctx, tid)
	if err != nil {
		return approval.DecisionFacts{}, fmt.Errorf("read policy: %w", err)
	}
	var below []memberid.ID
	if approval.SubtreeNeeded(c, r) {
		nodes, err := h.team.Subtree(ctx, tenancy.ID(tid), c.MembershipID.String())
		if err != nil {
			return approval.DecisionFacts{}, fmt.Errorf("subtree: %w", err)
		}
		below = approval.Below(c.MembershipID, hierarchy.IDs(nodes))
	}
	return approval.NewDecisionFacts(v.Policy, c, below), nil
}
