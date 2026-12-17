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
	AssignTo       *unverifiedcontact.MembershipID
	ConfirmInCrm   bool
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
	now           func() time.Time
	newPurchaseID func() platformlead.PurchaseID
}

// NewRequestPurchaseHandler wires the handler. newPurchaseID is injected per TestArch_HandlersInjectIDFactory.
func NewRequestPurchaseHandler(leads platformlead.Repository, now func() time.Time, newPurchaseID func() platformlead.PurchaseID) RequestPurchaseHandler {
	if now == nil {
		panic("command: NewRequestPurchaseHandler now required")
	}
	if newPurchaseID == nil {
		panic("command: NewRequestPurchaseHandler newPurchaseID required")
	}
	return RequestPurchaseHandler{leads: leads, now: now, newPurchaseID: newPurchaseID}
}

// Handle requests the purchase. The refusals are the aggregate's sentinels ([platformlead.ErrSoldOut], ErrAlreadyOwned,
// ErrPurchasePending, ErrUnlisted); an unknown lead is [ErrLeadNotFound].
func (h RequestPurchaseHandler) Handle(ctx context.Context, cmd RequestPurchaseCommand) (RequestPurchaseResult, error) {
	id := h.newPurchaseID()
	now := h.now()
	err := h.leads.UpdateByID(ctx, cmd.PlatformLeadID, func(l *platformlead.PlatformLead) (bool, error) {
		return true, l.RequestPurchase(id, cmd.TenantID, cmd.MembershipID, cmd.AssignTo, cmd.ConfirmInCrm, now)
	})
	switch {
	case errors.Is(err, platformlead.ErrNotFound):
		return RequestPurchaseResult{}, ErrLeadNotFound
	case err != nil:
		return RequestPurchaseResult{}, fmt.Errorf("request purchase: %w", err)
	}
	return RequestPurchaseResult{PurchaseID: id}, nil
}
