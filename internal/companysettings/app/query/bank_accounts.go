package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// BankAccountView is the read model of a company bank account. The full account number never leaves
// the server: a person sees the last four digits.
type BankAccountView struct {
	ID                  string
	Name                string
	Bank                string
	Branch              string
	IFSC                string
	AccountNumberMasked string
	Active              bool
	// Label is what a deposit slip prints for the account.
	Label     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

func bankAccountView(a *bankaccount.Account) BankAccountView {
	f := a.Fields()
	return BankAccountView{
		ID: a.ID().String(), Name: f.Name, Bank: f.Bank, Branch: f.Branch, IFSC: f.IFSC,
		AccountNumberMasked: bankaccount.MaskedNumber(f.AccountNumber), Active: a.Active(), Label: a.Label(),
		CreatedAt: a.CreatedAt(), UpdatedAt: a.UpdatedAt(),
	}
}

// ListBankAccountsHandler reads the company's accounts, active first.
type ListBankAccountsHandler struct {
	accounts bankaccount.Repository
}

// NewListBankAccountsHandler wires the handler.
func NewListBankAccountsHandler(accounts bankaccount.Repository) ListBankAccountsHandler {
	if accounts == nil {
		panic("query: NewListBankAccountsHandler accounts required")
	}
	return ListBankAccountsHandler{accounts: accounts}
}

// Handle returns the accounts.
func (h ListBankAccountsHandler) Handle(ctx context.Context, tenantID tenant.ID) ([]BankAccountView, error) {
	if tenantID == "" {
		return nil, errors.New("list bank accounts: tenant id required")
	}
	rows, err := h.accounts.List(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list bank accounts: %w", err)
	}
	out := make([]BankAccountView, len(rows))
	for i, a := range rows {
		out[i] = bankAccountView(a)
	}
	return out, nil
}

// GetBankAccountHandler reads one account.
type GetBankAccountHandler struct {
	accounts bankaccount.Repository
}

// NewGetBankAccountHandler wires the handler.
func NewGetBankAccountHandler(accounts bankaccount.Repository) GetBankAccountHandler {
	if accounts == nil {
		panic("query: NewGetBankAccountHandler accounts required")
	}
	return GetBankAccountHandler{accounts: accounts}
}

// Handle returns the account or [bankaccount.ErrNotFound].
func (h GetBankAccountHandler) Handle(ctx context.Context, tenantID tenant.ID, id bankaccount.ID) (BankAccountView, error) {
	a, err := h.accounts.GetByID(ctx, tenantID, id)
	if err != nil {
		return BankAccountView{}, fmt.Errorf("get bank account: %w", err)
	}
	return bankAccountView(a), nil
}
