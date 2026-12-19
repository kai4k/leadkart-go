package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// PrintBankAccountQuery asks one account as a document prints it. It answers the number in full, so it
// serves other modules only and has no route.
type PrintBankAccountQuery struct {
	TenantID  tenant.ID
	AccountID bankaccount.ID
}

// PrintBankAccountHandler reads one account for printing, switched off or not.
type PrintBankAccountHandler struct {
	accounts BankAccountLoader
}

// NewPrintBankAccountHandler wires the handler.
func NewPrintBankAccountHandler(accounts BankAccountLoader) PrintBankAccountHandler {
	if accounts == nil {
		panic("query: NewPrintBankAccountHandler accounts required")
	}
	return PrintBankAccountHandler{accounts: accounts}
}

// Handle answers the account ([bankaccount.ErrNotFound]).
func (h PrintBankAccountHandler) Handle(ctx context.Context, q PrintBankAccountQuery) (BankLines, error) {
	a, err := h.accounts.GetByID(ctx, q.TenantID, q.AccountID)
	if err != nil {
		return BankLines{}, fmt.Errorf("print bank account: %w", err)
	}
	f := a.Fields()
	return BankLines{Name: f.Name, Bank: f.Bank, Branch: f.Branch, IFSC: f.IFSC, AccountNumber: f.AccountNumber}, nil
}
