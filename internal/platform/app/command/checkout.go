package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// MaxCheckoutLines is the most leads one checkout takes.
const MaxCheckoutLines = 50

// The result of a checkout line, as the wire names it. The last two are the account's own codes, answered by the lines that were not
// requested because the account had no room left (an account blocked at the start is refused whole, before the checkout).
const (
	LineRequested          = "requested"
	LineLeadSoldOut        = "lead_sold_out"
	LineAlreadyOwned       = "already_owned"
	LinePurchasePending    = "purchase_pending"
	LineLeadNotFound       = "lead_not_found"
	LineAllowanceExhausted = "allowance_exhausted"
	LineDailyCapReached    = "daily_cap_reached"
)

// Capacity is the room a company has to buy: what its allowance and its day still hold; nil is no limit.
type Capacity struct {
	AllowanceLeft *int
	DailyLeft     *int
	// Pending is the purchases requested that the account has not answered: each will take one of the allowance and of the day.
	Pending int
}

// CapacityReader reads a company's room to buy.
type CapacityReader interface {
	Capacity(ctx context.Context, tenant platformlead.TenantID) (Capacity, error)
}

// PurchaseRequester takes a slot on one lead for a company; [RequestPurchaseHandler] is the one that does.
type PurchaseRequester interface {
	Handle(ctx context.Context, cmd RequestPurchaseCommand) (RequestPurchaseResult, error)
}

// CheckoutCommand is a company's cart: the leads, in the order given, and the colleague who receives each bought lead in the CRM.
type CheckoutCommand struct {
	TenantID             platformlead.TenantID
	MembershipID         unverifiedcontact.MembershipID
	LeadIDs              []platformlead.ID
	AssignToMembershipID unverifiedcontact.MembershipID
}

// CheckoutLine is what became of one lead of the cart.
type CheckoutLine struct {
	LeadID     platformlead.ID
	Result     string
	PurchaseID platformlead.PurchaseID // set when the line was requested
}

// CheckoutResult has a line for every lead of the cart, in the order given.
type CheckoutResult struct {
	Lines []CheckoutLine
}

// CheckoutHandler buys a cart. It is no transaction: each line is its own purchase request (one lead, one transaction, the saga of
// ADR 0086), so a refusal of one never undoes or stops the others. It asks the account once for its room and stops requesting when
// that room is used by the lines already requested; the account's own charge, in the saga, stays the decision.
type CheckoutHandler struct {
	requester PurchaseRequester
	capacity  CapacityReader
}

// NewCheckoutHandler wires the handler.
func NewCheckoutHandler(requester PurchaseRequester, capacity CapacityReader) CheckoutHandler {
	if requester == nil || capacity == nil {
		panic("command: NewCheckoutHandler all dependencies required")
	}
	return CheckoutHandler{requester: requester, capacity: capacity}
}

// Handle answers a line for every lead. A cart of none, of more than [MaxCheckoutLines] or with a lead twice is refused before
// anything is asked (a field refusal of lead_ids, invalid_lines). A failure that is no line's refusal stops the checkout and is
// returned: the lines requested before it are recorded purchases the buyer finds in My purchases.
func (h CheckoutHandler) Handle(ctx context.Context, cmd CheckoutCommand) (CheckoutResult, error) {
	if err := CheckCart(cmd.LeadIDs); err != nil {
		return CheckoutResult{}, err
	}
	room, err := h.capacity.Capacity(ctx, cmd.TenantID)
	if err != nil {
		return CheckoutResult{}, fmt.Errorf("checkout: read the account: %w", err)
	}
	room.holdPending()
	out := CheckoutResult{Lines: make([]CheckoutLine, 0, len(cmd.LeadIDs))}
	for _, lead := range cmd.LeadIDs {
		if why := room.refusal(); why != "" {
			out.Lines = append(out.Lines, CheckoutLine{LeadID: lead, Result: why})
			continue
		}
		res, err := h.requester.Handle(ctx, RequestPurchaseCommand{
			PlatformLeadID: lead, TenantID: cmd.TenantID, MembershipID: cmd.MembershipID, AssignToMembershipID: cmd.AssignToMembershipID,
		})
		if result, refused := lineRefusal(err); refused {
			out.Lines = append(out.Lines, CheckoutLine{LeadID: lead, Result: result})
			continue
		} else if err != nil {
			return out, fmt.Errorf("checkout: line %s: %w", lead, err)
		}
		room.use()
		out.Lines = append(out.Lines, CheckoutLine{LeadID: lead, Result: LineRequested, PurchaseID: res.PurchaseID})
	}
	return out, nil
}

// refusal is why no further line is requested: the allowance or the day is used up.
func (c *Capacity) refusal() string {
	switch {
	case c.AllowanceLeft != nil && *c.AllowanceLeft <= 0:
		return LineAllowanceExhausted
	case c.DailyLeft != nil && *c.DailyLeft <= 0:
		return LineDailyCapReached
	}
	return ""
}

// use takes a requested line's share of the room.
func (c *Capacity) use() {
	if c.AllowanceLeft != nil {
		left := *c.AllowanceLeft - 1
		c.AllowanceLeft = &left
	}
	if c.DailyLeft != nil {
		left := *c.DailyLeft - 1
		c.DailyLeft = &left
	}
}

// lineRefusal maps a request's refusal to the line's result; any other error is not a line's own.
func lineRefusal(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrLeadNotFound), errors.Is(err, platformlead.ErrUnlisted):
		return LineLeadNotFound, true // an unlisted lead is not found: a company never learns what it may not see
	case errors.Is(err, platformlead.ErrSoldOut):
		return LineLeadSoldOut, true
	case errors.Is(err, platformlead.ErrAlreadyOwned):
		return LineAlreadyOwned, true
	case errors.Is(err, platformlead.ErrPurchasePending):
		return LinePurchasePending, true
	}
	return "", false
}

// CheckCart refuses a cart of none, of more than [MaxCheckoutLines] or with a lead twice: a field refusal of lead_ids, invalid_lines.
func CheckCart(leads []platformlead.ID) error {
	if len(leads) == 0 || len(leads) > MaxCheckoutLines {
		return fieldcheck.Invalid(platformlead.ErrInvalid, "lead_ids", "invalid_lines", "a checkout takes 1 to %d leads", MaxCheckoutLines)
	}
	seen := make(map[platformlead.ID]struct{}, len(leads))
	for _, id := range leads {
		if _, dup := seen[id]; dup {
			return fieldcheck.Invalid(platformlead.ErrInvalid, "lead_ids", "invalid_lines", "a lead is in the cart twice")
		}
		seen[id] = struct{}{}
	}
	return nil
}

// holdPending takes what pending purchases will use out of the room: the allowance is spent first, and a charge counts against the day.
func (c *Capacity) holdPending() {
	for _, left := range []**int{&c.AllowanceLeft, &c.DailyLeft} {
		if *left != nil {
			v := max(**left-c.Pending, 0)
			*left = &v
		}
	}
	c.Pending = 0
}
