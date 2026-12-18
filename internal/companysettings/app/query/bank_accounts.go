package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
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

// ViewOfBankAccount maps an account to its read model (the list reader and the single read share it, so
// they can never disagree on a field).
func ViewOfBankAccount(a *bankaccount.Account) BankAccountView {
	f := a.Fields()
	return BankAccountView{
		ID: a.ID().String(), Name: f.Name, Bank: f.Bank, Branch: f.Branch, IFSC: f.IFSC,
		AccountNumberMasked: bankaccount.MaskedNumber(f.AccountNumber), Active: a.Active(), Label: a.Label(),
		CreatedAt: a.CreatedAt(), UpdatedAt: a.UpdatedAt(),
	}
}

// BankAccountReader is the read side of the accounts, declared with its consumer.
type BankAccountReader interface {
	// ListPage returns the company's accounts newest first after cursor, at most limit.
	ListPage(ctx context.Context, tenantID tenant.ID, cursor pagination.Cursor, limit int) ([]BankAccountView, error)
}

// ListBankAccountsQuery is the cursor-paginated list of the company's accounts.
type ListBankAccountsQuery struct {
	TenantID tenant.ID
	Cursor   pagination.Cursor
	PageSize int
}

// ListBankAccountsHandler reads a keyset page of the company's accounts, newest first.
type ListBankAccountsHandler struct {
	accounts BankAccountReader
}

// NewListBankAccountsHandler wires the handler.
func NewListBankAccountsHandler(accounts BankAccountReader) ListBankAccountsHandler {
	if accounts == nil {
		panic("query: NewListBankAccountsHandler accounts required")
	}
	return ListBankAccountsHandler{accounts: accounts}
}

// Handle returns one page (one row more than the page holds, for HasMore).
func (h ListBankAccountsHandler) Handle(ctx context.Context, q ListBankAccountsQuery) (pagination.Page[BankAccountView], error) {
	if q.TenantID == "" {
		return pagination.Page[BankAccountView]{}, errors.New("list bank accounts: tenant id required")
	}
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.accounts.ListPage(ctx, q.TenantID, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[BankAccountView]{}, fmt.Errorf("list bank accounts: %w", err)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListCompanySettingsBankAccounts, q.TenantID), func(v BankAccountView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.CreatedAt, ID: v.ID}
	})
	if err != nil {
		return pagination.Page[BankAccountView]{}, err
	}
	if page.Items == nil {
		page.Items = []BankAccountView{}
	}
	return page, nil
}

// GetBankAccountQuery selects one account.
type GetBankAccountQuery struct {
	TenantID tenant.ID
	ID       bankaccount.ID
}

// GetBankAccountHandler reads one account.
type GetBankAccountHandler struct {
	accounts BankAccountLoader
}

// NewGetBankAccountHandler wires the handler.
func NewGetBankAccountHandler(accounts BankAccountLoader) GetBankAccountHandler {
	if accounts == nil {
		panic("query: NewGetBankAccountHandler accounts required")
	}
	return GetBankAccountHandler{accounts: accounts}
}

// Handle returns the account or [bankaccount.ErrNotFound].
func (h GetBankAccountHandler) Handle(ctx context.Context, q GetBankAccountQuery) (BankAccountView, error) {
	a, err := h.accounts.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return BankAccountView{}, fmt.Errorf("get bank account: %w", err)
	}
	return ViewOfBankAccount(a), nil
}
