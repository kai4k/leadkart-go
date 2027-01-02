package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

// ErrTermsNeedManage is returned when a confirm asks for credit terms longer than the customer's
// standard terms without holding orders.credit.manage. Map to HTTP 403.
var ErrTermsNeedManage = errors.New("orders: credit terms longer than the customer's standard need orders.credit.manage")

// ErrCreditOverrideDenied is returned when a held confirm carries an override reason from a caller
// without orders.credit.override (rather than answering the hold as if no override was asked). Map to
// HTTP 403.
var ErrCreditOverrideDenied = errors.New("orders confirm_order: overriding a credit hold needs orders.credit.override")

// StandardTermsReader answers a customer's standard credit terms (the account's own, else the company
// default): terms asked for beyond them need orders.credit.manage, at the quotation and again at confirm.
type StandardTermsReader interface {
	StandardTerms(ctx context.Context, tenantID tenancy.ID, customerLeadID string) (int, error)
}

// standardTerms is the [StandardTermsReader] over the customer accounts and the company's credit rules.
type standardTerms struct {
	accounts customeraccount.Repository
	rules    CreditRulesReader
}

// NewStandardTerms wires a [StandardTermsReader].
func NewStandardTerms(accounts customeraccount.Repository, rules CreditRulesReader) StandardTermsReader {
	if accounts == nil || rules == nil {
		panic("command: NewStandardTerms needs the customer accounts and the credit rules")
	}
	return standardTerms{accounts: accounts, rules: rules}
}

// StandardTerms implements [StandardTermsReader].
func (s standardTerms) StandardTerms(ctx context.Context, tid tenancy.ID, lead string) (int, error) {
	rules, err := s.rules.CreditRules(ctx, tid)
	if err != nil {
		return 0, fmt.Errorf("read credit rules: %w", err)
	}
	acc, err := s.accounts.GetByID(ctx, tid, lead)
	if err != nil {
		return 0, fmt.Errorf("read customer account: %w", err)
	}
	return customeraccount.ResolveTerms(nil, acc, rules.DefaultTermsDays), nil
}

// checkAskedTerms refuses terms longer than the customer's standard from a caller without
// orders.credit.manage ([ErrTermsNeedManage]); nil asks for nothing.
func checkAskedTerms(ctx context.Context, standard StandardTermsReader, tid tenancy.ID, lead string, asked *int, canManage bool) error {
	if asked == nil || canManage {
		return nil
	}
	days, err := standard.StandardTerms(ctx, tid, lead)
	if err != nil {
		return err
	}
	if *asked > days {
		return ErrTermsNeedManage
	}
	return nil
}

// CreditHoldError is the credit gate stopping a confirm (HTTP 409 credit_hold): the reasons, the
// customer's exposure and the limit it was judged against.
type CreditHoldError struct {
	Reasons       []customeraccount.Reason
	ExposurePaise int64
	LimitPaise    int64
	// CreditToApplyPaise is the credit to apply the exposure is net of and the overdue part is covered by.
	CreditToApplyPaise int64
}

// Error implements error.
func (e *CreditHoldError) Error() string {
	return fmt.Sprintf("orders: the customer's credit is on hold (%v)", e.Reasons)
}

// CreditRules are the company rules the credit gate and the terms resolution read, from the Orders
// replica of the commerce policy.
type CreditRules struct {
	Enabled           bool
	Enforcement       string
	DefaultLimitPaise int64
	DefaultTermsDays  int
	BlockOnOverdue    bool
	OverdueGraceDays  int
	// OffsetMinutes is the UTC offset of the company's business day.
	OffsetMinutes int
}

// CreditRulesReader reads [CreditRules]; the pg adapter joins the transaction on ctx.
type CreditRulesReader interface {
	CreditRules(ctx context.Context, tenantID tenancy.ID) (CreditRules, error)
}

// gateInputFor builds the credit gate's input from the rules, the account and the exposure: the limit judged net of the
// credit to apply, the overdue part (read at the cutoff [overdueCutoff]) covered by it.
func gateInputFor(rules CreditRules, acc *customeraccount.Account, ex customeraccount.Exposure, orderTotalPaise int64) customeraccount.GateInput {
	return customeraccount.GateInput{
		Enabled: rules.Enabled, Enforcement: rules.Enforcement, DefaultLimitPaise: rules.DefaultLimitPaise,
		BlockOnOverdue: rules.BlockOnOverdue, Account: acc,
		ExposurePaise: ex.TotalPaise(), OrderTotalPaise: orderTotalPaise, OverduePaise: ex.OverduePaise, CreditToApplyPaise: ex.CreditToApplyPaise,
	}
}

// overdueCutoff is the day a bill must fall due before to be overdue for the gate: the company's business day at now
// less its overdue grace days.
func overdueCutoff(rules CreditRules, now time.Time) time.Time {
	return customeraccount.OverdueCutoff(now, rules.OffsetMinutes, rules.OverdueGraceDays)
}

// SetCustomerAccountCommand replaces a customer's credit terms, limit and hold (orders.credit.manage).
type SetCustomerAccountCommand struct {
	TenantID        tenancy.ID
	CustomerLeadID  string
	TermsDays       *int
	LimitPaise      *int64
	Hold            customeraccount.Hold
	HoldReason      string
	Reason          string
	ExpectedVersion int64
	By              memberid.ID
	// PriceTier is ptr or pts; "" keeps what the account has.
	PriceTier string
}

// SetCustomerAccountHandler changes an account with a history row.
type SetCustomerAccountHandler struct {
	uow      pg.UnitOfWork
	accounts customeraccount.Repository
	now      func() time.Time
}

// NewSetCustomerAccountHandler wires the handler.
func NewSetCustomerAccountHandler(uow pg.UnitOfWork, accounts customeraccount.Repository, now func() time.Time) SetCustomerAccountHandler {
	if now == nil {
		panic("NewSetCustomerAccountHandler requires a clock")
	}
	return SetCustomerAccountHandler{uow: uow, accounts: accounts, now: now}
}

// Handle stores the change. [customeraccount.ErrInvalid] and [customeraccount.ErrVersionConflict]
// are the caller's answers.
func (h SetCustomerAccountHandler) Handle(ctx context.Context, cmd SetCustomerAccountCommand) error {
	if cmd.TenantID == "" || cmd.CustomerLeadID == "" {
		return errors.New("orders set_customer_account: tenant and customer lead id required")
	}
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.accounts.UpdateByID(ctx, cmd.TenantID, cmd.CustomerLeadID, cmd.ExpectedVersion, func(a *customeraccount.Account) (bool, error) {
			if err := a.Change(customeraccount.ChangeInput{
				TermsDays: cmd.TermsDays, LimitPaise: cmd.LimitPaise, Hold: cmd.Hold, HoldReason: cmd.HoldReason,
				Reason: cmd.Reason, By: cmd.By, Now: h.now().UTC(), PriceTier: cmd.PriceTier,
			}); err != nil {
				return false, err
			}
			return true, nil
		})
	})
	if err != nil {
		return fmt.Errorf("orders set_customer_account: %w", err)
	}
	return nil
}
