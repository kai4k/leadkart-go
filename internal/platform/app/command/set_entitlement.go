package command

import (
	"context"
	"errors"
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

// CompanyRef is a company's name and slug, as its lead account keeps them.
type CompanyRef struct{ Name, Slug string }

// ErrCompanyNotFound is the directory's answer for a company that is not registered.
var ErrCompanyNotFound = errors.New("company not found")

// CompanyNamer names a registered company: the port to Identity, which owns the name and the slug.
type CompanyNamer interface {
	Company(ctx context.Context, tenant leadaccount.TenantID) (CompanyRef, error)
}

// SetEntitlementHandler replaces a company's entitlement under the account's lock: one aggregate, one transaction. A registered
// company that has no account (its registration event was lost) gets one first, so staff always have a way out.
type SetEntitlementHandler struct {
	accounts  leadaccount.Repository
	companies CompanyNamer
	now       func() time.Time
}

// NewSetEntitlementHandler wires the handler.
func NewSetEntitlementHandler(accounts leadaccount.Repository, companies CompanyNamer, now func() time.Time) SetEntitlementHandler {
	if now == nil {
		panic("command: NewSetEntitlementHandler now required")
	}
	return SetEntitlementHandler{accounts: accounts, companies: companies, now: now}
}

// Handle sets the entitlement. A refusal names its field (a *fieldcheck.Error matching [leadaccount.ErrInvalid]);
// a company without an account is [leadaccount.ErrNotFound].
func (h SetEntitlementHandler) Handle(ctx context.Context, cmd SetEntitlementCommand) error {
	now := h.now()
	e, err := leadaccount.NewEntitlement(cmd.Mode, cmd.AllowanceTotal, cmd.EndsOn, cmd.DailyCap, leadaccount.BusinessDay(now))
	if err != nil {
		return fmt.Errorf("set entitlement: %w", err)
	}
	set := func() error {
		return h.accounts.UpdateByID(ctx, cmd.TenantID, func(a *leadaccount.LeadAccount) (bool, error) {
			if err := a.ChangeEntitlement(e, cmd.ByPerson, cmd.Reason, now); err != nil {
				return false, err
			}
			return true, nil
		})
	}
	err = set()
	if errors.Is(err, leadaccount.ErrNotFound) {
		if err = h.createAccount(ctx, cmd.TenantID, now); err == nil {
			err = set()
		}
	}
	if err != nil {
		return fmt.Errorf("set entitlement: %w", err)
	}
	return nil
}

// createAccount gives a registered company its account; a company that is not registered stays [leadaccount.ErrNotFound].
func (h SetEntitlementHandler) createAccount(ctx context.Context, id leadaccount.TenantID, now time.Time) error {
	ref, err := h.companies.Company(ctx, id)
	if errors.Is(err, ErrCompanyNotFound) {
		return leadaccount.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("name the company: %w", err)
	}
	a, err := leadaccount.NewForTenant(id, ref.Name, ref.Slug, now)
	if err != nil {
		return fmt.Errorf("new account: %w", err)
	}
	if err := h.accounts.Add(ctx, a); err != nil && !errors.Is(err, leadaccount.ErrExists) {
		return fmt.Errorf("add account: %w", err)
	}
	return nil
}
