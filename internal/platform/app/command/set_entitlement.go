package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// SetEntitlementCommand is staff setting a company's entitlement (design call 2): the mode and, for a complimentary
// company, its allowance, end date and daily cap, with the reason they gave. ByPerson is the operator person.
type SetEntitlementCommand struct {
	TenantID       leadaccount.TenantID
	Mode           leadaccount.PricingMode
	AllowanceTotal *int
	EndsOn         *time.Time
	DailyCap       *int
	ByPerson       string
	Reason         string
}

// SetEntitlementHandler replaces a company's entitlement under the account's lock: one aggregate, one transaction.
type SetEntitlementHandler struct {
	accounts leadaccount.Repository
	now      func() time.Time
}

// NewSetEntitlementHandler wires the handler.
func NewSetEntitlementHandler(accounts leadaccount.Repository, now func() time.Time) SetEntitlementHandler {
	if now == nil {
		panic("command: NewSetEntitlementHandler now required")
	}
	return SetEntitlementHandler{accounts: accounts, now: now}
}

// Handle sets the entitlement. A refusal names its field (a *fieldcheck.Error matching [leadaccount.ErrInvalid]);
// a company without an account is [leadaccount.ErrNotFound].
func (h SetEntitlementHandler) Handle(ctx context.Context, cmd SetEntitlementCommand) error {
	now := h.now()
	e, err := leadaccount.NewEntitlement(cmd.Mode, cmd.AllowanceTotal, cmd.EndsOn, cmd.DailyCap, leadaccount.BusinessDay(now))
	if err != nil {
		return fmt.Errorf("set entitlement: %w", err)
	}
	err = h.accounts.UpdateByID(ctx, cmd.TenantID, func(a *leadaccount.LeadAccount) (bool, error) {
		if err := a.ChangeEntitlement(e, cmd.ByPerson, cmd.Reason, now); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("set entitlement: %w", err)
	}
	return nil
}
