package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// InitialiseLeadAccountCommand is "a company just registered: give it a lead account". Driven by the
// identity.tenant_registered.v1 subscriber, never the request path. The company name is the event's display name,
// the slug its slug (the account keeps both so platform screens name companies without a cross-module read, design
// call 22).
type InitialiseLeadAccountCommand struct {
	TenantID    leadaccount.TenantID
	CompanyName string
	CompanySlug string
}

// InitialiseLeadAccountResult tells the subscriber whether the account already existed (a replay).
type InitialiseLeadAccountResult struct {
	AlreadyExisted bool
}

// InitialiseLeadAccountHandler creates a company's paid, empty account. One aggregate, one Add: a replay finds the
// account (ErrExists) and changes nothing, so a staff-set entitlement survives a redelivered registration.
type InitialiseLeadAccountHandler struct {
	accounts leadaccount.Repository
	now      func() time.Time
}

// NewInitialiseLeadAccountHandler wires the handler.
func NewInitialiseLeadAccountHandler(accounts leadaccount.Repository, now func() time.Time) InitialiseLeadAccountHandler {
	if now == nil {
		panic("command: NewInitialiseLeadAccountHandler now required")
	}
	return InitialiseLeadAccountHandler{accounts: accounts, now: now}
}

// Handle creates the account; a company that has one is AlreadyExisted, not an error.
func (h InitialiseLeadAccountHandler) Handle(ctx context.Context, cmd InitialiseLeadAccountCommand) (InitialiseLeadAccountResult, error) {
	a, err := leadaccount.NewForTenant(cmd.TenantID, cmd.CompanyName, cmd.CompanySlug, h.now())
	if err != nil {
		return InitialiseLeadAccountResult{}, fmt.Errorf("initialise lead account: %w", err)
	}
	switch err := h.accounts.Add(ctx, a); {
	case errors.Is(err, leadaccount.ErrExists):
		return InitialiseLeadAccountResult{AlreadyExisted: true}, nil
	case err != nil:
		return InitialiseLeadAccountResult{}, fmt.Errorf("initialise lead account: %w", err)
	}
	return InitialiseLeadAccountResult{}, nil
}
