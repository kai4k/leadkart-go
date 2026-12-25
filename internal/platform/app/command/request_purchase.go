package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// ErrLeadNotFound signals an unknown lead, or one the company may not see (unlisted: the port answers 404 for both).
var ErrLeadNotFound = errors.New("request purchase: lead not found")

// RequestPurchaseCommand is a company's "buy this lead": the lead, the buying company and member, and what the buyer
// wants done with it once it is theirs. The price is not an input: the lead holds it.
type RequestPurchaseCommand struct {
	PlatformLeadID platformlead.ID
	TenantID       platformlead.TenantID
	MembershipID   unverifiedcontact.MembershipID
	// AssignToMembershipID is the member who receives the lead in the CRM once bought (empty: the company's pool). The port has judged the buyer may hand it to them.
	AssignToMembershipID unverifiedcontact.MembershipID
}

// RequestPurchaseResult is the new, pending purchase.
type RequestPurchaseResult struct {
	PurchaseID platformlead.PurchaseID
}

// OwnCustomerChecker says whether a listing is of one of the company's own customers, which the marketplace does not offer it (PBI-19).
type OwnCustomerChecker interface {
	// HidesLead is true when the lead's number is a customer's of the company and the company has not bought the lead.
	HidesLead(ctx context.Context, tenant platformlead.TenantID, lead platformlead.ID) (bool, error)
}

// RequestPurchaseHandler is the first step of the purchase saga (ADR 0086): it takes a slot on the lead and records the
// purchase pending, in one transaction on one aggregate. The repository publishes the request event in that
// transaction; the company's account answers it in its own (ChargeAccountHandler), and the lead settles on the answer.
type RequestPurchaseHandler struct {
	leads         platformlead.Repository
	customers     OwnCustomerChecker
	now           func() time.Time
	newPurchaseID func() platformlead.PurchaseID
}

// NewRequestPurchaseHandler wires the handler. newPurchaseID is injected per TestArch_HandlersInjectIDFactory.
func NewRequestPurchaseHandler(leads platformlead.Repository, customers OwnCustomerChecker, now func() time.Time, newPurchaseID func() platformlead.PurchaseID) RequestPurchaseHandler {
	if customers == nil {
		panic("command: NewRequestPurchaseHandler customers required")
	}
	if now == nil {
		panic("command: NewRequestPurchaseHandler now required")
	}
	if newPurchaseID == nil {
		panic("command: NewRequestPurchaseHandler newPurchaseID required")
	}
	return RequestPurchaseHandler{leads: leads, customers: customers, now: now, newPurchaseID: newPurchaseID}
}

// Handle requests the purchase. The refusals are the aggregate's sentinels ([platformlead.ErrSoldOut], ErrAlreadyOwned,
// ErrPurchasePending, ErrUnlisted); an unknown lead, or one of the
// company's own customer, is [ErrLeadNotFound].
func (h RequestPurchaseHandler) Handle(ctx context.Context, cmd RequestPurchaseCommand) (RequestPurchaseResult, error) {
	id := h.newPurchaseID()
	var opts []platformlead.PurchaseOption
	if cmd.AssignToMembershipID != "" {
		opts = append(opts, platformlead.AssignTo(cmd.AssignToMembershipID))
	}
	now := h.now()
	hidden, err := h.customers.HidesLead(ctx, cmd.TenantID, cmd.PlatformLeadID)
	switch {
	case err != nil:
		return RequestPurchaseResult{}, fmt.Errorf("request purchase: own customers: %w", err)
	case hidden:
		return RequestPurchaseResult{}, ErrLeadNotFound
	}
	err = h.leads.UpdateByID(ctx, cmd.PlatformLeadID, func(l *platformlead.PlatformLead) (bool, error) {
		return true, l.RequestPurchase(id, cmd.TenantID, cmd.MembershipID, now, opts...)
	})
	switch {
	case errors.Is(err, platformlead.ErrNotFound):
		return RequestPurchaseResult{}, ErrLeadNotFound
	case err != nil:
		return RequestPurchaseResult{}, fmt.Errorf("request purchase: %w", err)
	}
	return RequestPurchaseResult{PurchaseID: id}, nil
}
