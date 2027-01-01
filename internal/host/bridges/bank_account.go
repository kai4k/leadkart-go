// bank_account.go — the adapter that answers Orders' question "what is this bank
// account, and may a deposit slip be paid into it" from the company settings module, which owns the
// accounts. A module may not read another module's schema, so the read lives here.
package bridges

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
)

// BankAccount binds orderscommand.BankAccountReader to the company settings account query.
type BankAccount struct {
	Get   companysettingsquery.GetBankAccountHandler
	Print companysettingsquery.PrintBankAccountHandler
}

var _ orderscommand.BankAccountReader = BankAccount{}

// BankAccount satisfies orderscommand.BankAccountReader.
func (b BankAccount) BankAccount(ctx context.Context, tenantID tenancy.ID, id string) (orderscommand.BankAccountInfo, error) {
	v, err := b.Get.Handle(ctx, companysettingsquery.GetBankAccountQuery{TenantID: tenantID, ID: bankaccount.ID(id)})
	if errors.Is(err, bankaccount.ErrNotFound) {
		return orderscommand.BankAccountInfo{}, orderscommand.ErrBankAccountNotFound
	}
	if err != nil {
		return orderscommand.BankAccountInfo{}, err
	}
	return orderscommand.BankAccountInfo{Label: v.Label, Active: v.Active}, nil
}

// BankLines satisfies orderscommand.BankAccountReader.
func (b BankAccount) BankLines(ctx context.Context, tenantID tenancy.ID, id string) (invoice.Bank, error) {
	v, err := b.Print.Handle(ctx, companysettingsquery.PrintBankAccountQuery{TenantID: tenantID, AccountID: bankaccount.ID(id)})
	if errors.Is(err, bankaccount.ErrNotFound) {
		return invoice.Bank{}, orderscommand.ErrBankAccountNotFound
	}
	if err != nil {
		return invoice.Bank{}, err
	}
	return invoice.Bank(v), nil
}
