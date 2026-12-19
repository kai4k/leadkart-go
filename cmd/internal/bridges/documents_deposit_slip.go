package bridges

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
)

// DocumentDepositSlips answers the documents module's deposit slip reader from Orders' slip and
// Company Settings' bank account.
type DocumentDepositSlips struct {
	Slips    ordersquery.GetDepositSlipHandler
	Accounts companysettingsquery.PrintBankAccountHandler
}

// DepositSlip answers one slip. A slip carries no version, so its last change stands for one.
func (b DocumentDepositSlips) DepositSlip(ctx context.Context, tenantID tenant.ID, id string) (documentsquery.DepositSlipFacts, error) {
	var none documentsquery.DepositSlipFacts
	v, err := b.Slips.Handle(ctx, ordersquery.GetDepositSlipQuery{TenantID: tenantID, SlipID: depositslip.ID(id)})
	if errors.Is(err, depositslip.ErrNotFound) {
		return none, documentsquery.ErrFactsNotFound
	}
	if err != nil {
		return none, err
	}
	account, err := b.Accounts.Handle(ctx, companysettingsquery.PrintBankAccountQuery{
		TenantID: tenantID, AccountID: bankaccount.ID(v.BankAccountID),
	})
	if err != nil {
		return none, fmt.Errorf("account of the slip: %w", err)
	}
	facts := documentsquery.DepositSlipFacts{
		Number: v.NumberDisplay, ChangedAt: v.UpdatedAt, Date: expiry.BusinessDay(v.CreatedAt, commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes),
		Account: documentsquery.BankAccountFacts(account), TotalPaise: v.TotalPaise,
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
