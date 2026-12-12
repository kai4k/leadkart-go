package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CreateBankAccountCommand adds a company bank account (company_settings.manage).
type CreateBankAccountCommand struct {
	TenantID tenant.ID
	Fields   bankaccount.Fields
	By       membership.ID
}

// CreateBankAccountHandler adds an account.
type CreateBankAccountHandler struct {
	accounts bankaccount.Repository
	now      func() time.Time
	newID    func() bankaccount.ID
}

// NewCreateBankAccountHandler wires the handler.
func NewCreateBankAccountHandler(accounts bankaccount.Repository, now func() time.Time, newID func() bankaccount.ID) CreateBankAccountHandler {
	if accounts == nil || newID == nil {
		panic("command: NewCreateBankAccountHandler accounts and newID required")
	}
	if now == nil {
		panic("command: NewCreateBankAccountHandler now required")
	}
	return CreateBankAccountHandler{accounts: accounts, now: now, newID: newID}
}

// Handle stores the account and returns its id; [bankaccount.ErrInvalid] is the caller's answer.
func (h CreateBankAccountHandler) Handle(ctx context.Context, cmd CreateBankAccountCommand) (bankaccount.ID, error) {
	if cmd.TenantID == "" {
		return "", errors.New("create bank account: tenant id required")
	}
	a, err := bankaccount.NewAccount(h.newID(), cmd.TenantID, cmd.Fields, cmd.By, h.now().UTC())
	if err != nil {
		return "", fmt.Errorf("create bank account: %w", err)
	}
	if err := h.accounts.Add(ctx, a); err != nil {
		return "", fmt.Errorf("create bank account: %w", err)
	}
	return a.ID(), nil
}

// UpdateBankAccountCommand replaces an account's facts (company_settings.manage).
type UpdateBankAccountCommand struct {
	TenantID tenant.ID
	ID       bankaccount.ID
	Fields   bankaccount.Fields
}

// UpdateBankAccountHandler edits an account.
type UpdateBankAccountHandler struct {
	accounts bankaccount.Repository
	now      func() time.Time
}

// NewUpdateBankAccountHandler wires the handler.
func NewUpdateBankAccountHandler(accounts bankaccount.Repository, now func() time.Time) UpdateBankAccountHandler {
	if accounts == nil {
		panic("command: NewUpdateBankAccountHandler accounts required")
	}
	if now == nil {
		panic("command: NewUpdateBankAccountHandler now required")
	}
	return UpdateBankAccountHandler{accounts: accounts, now: now}
}

// Handle stores the new facts; [bankaccount.ErrNotFound] and [bankaccount.ErrInvalid] are the caller's answers.
func (h UpdateBankAccountHandler) Handle(ctx context.Context, cmd UpdateBankAccountCommand) error {
	err := h.accounts.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(a *bankaccount.Account) (bool, error) {
		if err := a.Edit(cmd.Fields, h.now().UTC()); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("update bank account: %w", err)
	}
	return nil
}

// SetBankAccountActiveCommand deactivates or reactivates an account (company_settings.manage).
type SetBankAccountActiveCommand struct {
	TenantID tenant.ID
	ID       bankaccount.ID
	Active   bool
}

// SetBankAccountActiveHandler activates or deactivates an account. A deactivated account takes no new
// slip; the slips already paid into it keep their label.
type SetBankAccountActiveHandler struct {
	accounts bankaccount.Repository
	now      func() time.Time
}

// NewSetBankAccountActiveHandler wires the handler.
func NewSetBankAccountActiveHandler(accounts bankaccount.Repository, now func() time.Time) SetBankAccountActiveHandler {
	if accounts == nil {
		panic("command: NewSetBankAccountActiveHandler accounts required")
	}
	if now == nil {
		panic("command: NewSetBankAccountActiveHandler now required")
	}
	return SetBankAccountActiveHandler{accounts: accounts, now: now}
}

// Handle changes the flag; [bankaccount.ErrNotFound] is the caller's answer.
func (h SetBankAccountActiveHandler) Handle(ctx context.Context, cmd SetBankAccountActiveCommand) error {
	err := h.accounts.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(a *bankaccount.Account) (bool, error) {
		if a.Active() == cmd.Active {
			return false, nil
		}
		if cmd.Active {
			a.Activate(h.now().UTC())
		} else {
			a.Deactivate(h.now().UTC())
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("set bank account active: %w", err)
	}
	return nil
}
