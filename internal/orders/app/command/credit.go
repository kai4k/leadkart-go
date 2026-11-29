package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

// ErrTermsNeedManage is returned when a confirm asks for credit terms longer than the customer's
// standard terms without holding orders.credit.manage. Map to HTTP 403.
var ErrTermsNeedManage = errors.New("orders confirm_order: terms longer than the customer's standard need orders.credit.manage")

// CreditHoldError is the credit gate stopping a confirm (HTTP 409 credit_hold): the reasons, the
// customer's exposure and the limit it was judged against.
type CreditHoldError struct {
	Reasons       []customeraccount.Reason
	ExposurePaise int64
	LimitPaise    int64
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
	CreditRules(ctx context.Context, tenantID tenant.ID) (CreditRules, error)
}

// gateInputFor builds the credit gate's input from the rules, the account and the exposure.
func gateInputFor(rules CreditRules, acc *customeraccount.Account, ex customeraccount.Exposure, orderTotalPaise int64, now time.Time) customeraccount.GateInput {
	return customeraccount.GateInput{
		Enabled: rules.Enabled, Enforcement: rules.Enforcement, DefaultLimitPaise: rules.DefaultLimitPaise,
		BlockOnOverdue: rules.BlockOnOverdue, OverdueGraceDays: rules.OverdueGraceDays, Account: acc,
		ExposurePaise: ex.TotalPaise(), OrderTotalPaise: orderTotalPaise, OldestDueOn: ex.OldestDueOn,
		Today: expiry.BusinessDay(now, rules.OffsetMinutes),
	}
}

// SetCustomerAccountCommand replaces a customer's credit terms, limit and hold (orders.credit.manage).
type SetCustomerAccountCommand struct {
	TenantID        tenant.ID
	CustomerLeadID  string
	TermsDays       *int
	LimitPaise      *int64
	Hold            customeraccount.Hold
	HoldReason      string
	Reason          string
	ExpectedVersion int64
	By              membership.ID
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
		now = time.Now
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
				Reason: cmd.Reason, By: cmd.By, Now: h.now().UTC(),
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
