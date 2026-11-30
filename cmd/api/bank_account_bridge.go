// bank_account_bridge.go — composition-root adapter that answers Orders' question "what is this bank
// account, and may a deposit slip be paid into it" from the company settings module, which owns the
// accounts. A module may not read another module's schema, so the read lives here.
package main

import (
	"context"
	"errors"

	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// bankAccountBridge binds orderscommand.BankAccountReader to the company settings account query.
type bankAccountBridge struct {
	get companysettingsquery.GetBankAccountHandler
}

var _ orderscommand.BankAccountReader = bankAccountBridge{}

// BankAccount satisfies orderscommand.BankAccountReader.
func (b bankAccountBridge) BankAccount(ctx context.Context, tenantID tenant.ID, id string) (orderscommand.BankAccountInfo, error) {
	v, err := b.get.Handle(ctx, companysettingsquery.GetBankAccountQuery{TenantID: tenantID, ID: bankaccount.ID(id)})
	if errors.Is(err, bankaccount.ErrNotFound) {
		return orderscommand.BankAccountInfo{}, orderscommand.ErrBankAccountNotFound
	}
	if err != nil {
		return orderscommand.BankAccountInfo{}, err
	}
	return orderscommand.BankAccountInfo{Label: v.Label, Active: v.Active}, nil
}
