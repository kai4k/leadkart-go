package bridges

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
)

// DocumentDepositSlips answers the documents module's deposit slip reader from Orders' slip and
// Company Settings' bank account.
type DocumentDepositSlips struct {
	Slips    ordersquery.GetDepositSlipHandler
	Accounts companysettingsquery.PrintBankAccountHandler
}

// DepositSlip answers one slip.
func (b DocumentDepositSlips) DepositSlip(ctx context.Context, tenantID tenancy.ID, id string) (documentsquery.DepositSlipFacts, error) {
	var none documentsquery.DepositSlipFacts
	v, err := b.Slips.Handle(ctx, ordersquery.GetDepositSlipQuery{TenantID: tenantID, SlipID: depositslip.ID(id)})
	if errors.Is(err, depositslip.ErrNotFound) {
		return none, documentsquery.ErrFactsNotFound
	}
	if err != nil {
		return none, err
	}
	facts := documentsquery.DepositSlipFacts{
		Number: v.NumberDisplay, Date: expiry.BusinessDay(v.CreatedAt, commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes),
		TotalPaise: v.TotalPaise,
	}
	if p := v.Printed; p != nil {
		seller := sellerFacts(p.Seller)
		facts.Seller, facts.Account = &seller, documentsquery.BankAccountFacts(p.Account)
	} else {
		account, err := b.Accounts.Handle(ctx, companysettingsquery.PrintBankAccountQuery{
			TenantID: tenantID, AccountID: bankaccount.ID(v.BankAccountID),
		})
		if err != nil {
			return none, fmt.Errorf("account of the slip: %w", err)
		}
		facts.Account = documentsquery.BankAccountFacts(account)
	}
	if v.DepositOn != nil {
		facts.Date = *v.DepositOn
	}
	for _, c := range v.Cheques {
		facts.Cheques = append(facts.Cheques, documentsquery.SlipChequeFacts{
			Number: c.Number, Date: c.ChequeDate, DraweeBank: c.DraweeBank, DrawerName: c.DrawerName, AmountPaise: c.AmountPaise,
		})
	}
	return facts, nil
}
