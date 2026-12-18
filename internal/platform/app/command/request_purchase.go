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

// ErrLeadInCrm signals a lead whose number a lead of the buying company's CRM already holds, bought without the buyer's confirmation.
var ErrLeadInCrm = errors.New("request purchase: the company already holds this number")

// RequestPurchaseCommand is a company's "buy this lead": the lead, the buying company and member, and whether the buyer confirms
// buying a number the company's CRM already holds. The price is not an input: the lead holds it.
type RequestPurchaseCommand struct {
	PlatformLeadID platformlead.ID
	TenantID       platformlead.TenantID
	MembershipID   unverifiedcontact.MembershipID
	ConfirmInCrm   bool
	// AssignToMembershipID is the member who receives the lead in the CRM once bought (empty: the company's pool). The port has judged the buyer may hand it to them.
	AssignToMembershipID unverifiedcontact.MembershipID
}

// RequestPurchaseResult is the new, pending purchase.
type RequestPurchaseResult struct {
	PurchaseID platformlead.PurchaseID
}

// RequestPurchaseHandler is the first step of the purchase saga (ADR 0086): it takes a slot on the lead and records the
// purchase pending, in one transaction on one aggregate. The repository publishes the request event in that
// transaction; the company's account answers it in its own (ChargeAccountHandler), and the lead settles on the answer.
type RequestPurchaseHandler struct {
	leads         platformlead.Repository
	crmPhones     CrmPhoneChecker
	now           func() time.Time
	newPurchaseID func() platformlead.PurchaseID
}

// NewRequestPurchaseHandler wires the handler. newPurchaseID is injected per TestArch_HandlersInjectIDFactory.
func NewRequestPurchaseHandler(leads platformlead.Repository, crmPhones CrmPhoneChecker, now func() time.Time, newPurchaseID func() platformlead.PurchaseID) RequestPurchaseHandler {
	if crmPhones == nil {
		panic("command: NewRequestPurchaseHandler crmPhones required")
	}
	if now == nil {
		panic("command: NewRequestPurchaseHandler now required")
	}
	if newPurchaseID == nil {
		panic("command: NewRequestPurchaseHandler newPurchaseID required")
	}
	return RequestPurchaseHandler{leads: leads, crmPhones: crmPhones, now: now, newPurchaseID: newPurchaseID}
}

// Handle requests the purchase. The refusals are the aggregate's sentinels ([platformlead.ErrSoldOut], ErrAlreadyOwned,
// ErrPurchasePending, ErrUnlisted); an unknown lead is [ErrLeadNotFound].
func (h RequestPurchaseHandler) Handle(ctx context.Context, cmd RequestPurchaseCommand) (RequestPurchaseResult, error) {
	// The projection is read before the lead is locked; its answer is applied after the lead's own refusals, so an unlisted lead is
	// not found and a sold-out one is sold out whatever the company holds.
	held, err := h.crmPhones.Holds(ctx, cmd.TenantID, cmd.PlatformLeadID)
	if err != nil {
		return RequestPurchaseResult{}, fmt.Errorf("request purchase: crm phones: %w", err)
	}
	id := h.newPurchaseID()
	var opts []platformlead.PurchaseOption
	if cmd.AssignToMembershipID != "" {
		opts = append(opts, platformlead.AssignTo(cmd.AssignToMembershipID))
	}
	if cmd.ConfirmInCrm {
		opts = append(opts, platformlead.ConfirmedInCrm())
	}
	now := h.now()
	err = h.leads.UpdateByID(ctx, cmd.PlatformLeadID, func(l *platformlead.PlatformLead) (bool, error) {
		if err := l.RequestPurchase(id, cmd.TenantID, cmd.MembershipID, now, opts...); err != nil {
			return false, err
		}
		if held && !cmd.ConfirmInCrm {
			return false, ErrLeadInCrm
		}
		return true, nil
	})
	switch {
	case errors.Is(err, platformlead.ErrNotFound):
		return RequestPurchaseResult{}, ErrLeadNotFound
	case err != nil:
		return RequestPurchaseResult{}, fmt.Errorf("request purchase: %w", err)
	}
	return RequestPurchaseResult{PurchaseID: id}, nil
}
