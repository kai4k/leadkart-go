package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

// ErrCustomerAccountNotFound is the answer for a customer lead the caller may not see (or that does
// not exist): the same answer, ADR 0075.
var ErrCustomerAccountNotFound = errors.New("orders query: customer account not found")

// CustomerAccountView is a customer's credit account with the position the gate judges it by.
type CustomerAccountView struct {
	Account      *customeraccount.Account
	CustomerName string
	// EffectiveTermsDays and EffectiveLimitPaise are what applies: the customer's own, else the
	// company default (a limit of 0 means no limit).
	EffectiveTermsDays  int
	EffectiveLimitPaise int64
	// DefaultTermsDays and DefaultLimitPaise are the company's (credit.default_terms_days and
	// credit.default_limit_paise): what a null on the account falls back to.
	DefaultTermsDays  int
	DefaultLimitPaise int64
	ExposurePaise     int64
	OverduePaise      int64
	OldestDueOn       *time.Time
	State             customeraccount.State
}

// GetCustomerAccountQuery reads one customer's account under the caller's lead scope.
type GetCustomerAccountQuery struct {
	TenantID       tenant.ID
	CustomerLeadID string
	Scope          leadscope.Scope
}

// GetCustomerAccountHandler reads an account with its exposure.
type GetCustomerAccountHandler struct {
	accounts  customeraccount.Repository
	exposure  customeraccount.ExposureReader
	leads     leadscope.LeadSource
	customers customerNames
	policy    PolicyReader
	now       func() time.Time
}

// NewGetCustomerAccountHandler wires the handler (WithPolicy required).
func NewGetCustomerAccountHandler(accounts customeraccount.Repository, exposure customeraccount.ExposureReader, leads leadscope.LeadSource, opts ...Option) GetCustomerAccountHandler {
	if accounts == nil || exposure == nil || leads == nil {
		panic("query: NewGetCustomerAccountHandler accounts, exposure and leads required")
	}
	st := newSettings(opts)
	if st.policy == nil {
		panic("query: NewGetCustomerAccountHandler needs WithPolicy")
	}
	return GetCustomerAccountHandler{accounts: accounts, exposure: exposure, leads: leads, customers: customerNames{st.customers}, policy: st.policy, now: st.now}
}

// InScope is the light scope probe a write runs first (RCV-M5): nil when the customer exists and is in
// the caller's lead scope, [ErrCustomerAccountNotFound] otherwise; it reads neither the policy nor the
// exposure.
func (h GetCustomerAccountHandler) InScope(ctx context.Context, q GetCustomerAccountQuery) error {
	if q.TenantID.IsZero() || q.CustomerLeadID == "" {
		return errors.New("orders get_customer_account: tenant and customer lead id required")
	}
	// an unknown lead is never visible, whatever the caller's scope (a company-wide caller included):
	// an account belongs to a customer that exists in the company
	found, visible, err := q.Scope.LeadAccess(ctx, h.leads, tenancy.ID(q.TenantID), q.CustomerLeadID)
	if err != nil {
		return fmt.Errorf("orders get_customer_account: scope: %w", err)
	}
	if !found || !visible {
		return ErrCustomerAccountNotFound
	}
	return nil
}

// Handle returns the account, or [ErrCustomerAccountNotFound] outside the caller's scope.
func (h GetCustomerAccountHandler) Handle(ctx context.Context, q GetCustomerAccountQuery) (CustomerAccountView, error) {
	if err := h.InScope(ctx, q); err != nil {
		return CustomerAccountView{}, err
	}
	p, err := h.policy.ReadPolicy(ctx, q.TenantID)
	if err != nil {
		return CustomerAccountView{}, fmt.Errorf("orders get_customer_account: policy: %w", err)
	}
	acc, err := h.accounts.Get(ctx, q.TenantID, q.CustomerLeadID)
	if err != nil {
		return CustomerAccountView{}, fmt.Errorf("orders get_customer_account: %w", err)
	}
	c := p.Policy.Credit
	today := expiry.BusinessDay(h.now(), p.Policy.Expiry.BusinessDayUTCOffsetMinutes)
	ex, err := h.exposure.Exposure(ctx, q.TenantID, q.CustomerLeadID, today.AddDate(0, 0, -c.OverdueGraceDays))
	if err != nil {
		return CustomerAccountView{}, fmt.Errorf("orders get_customer_account: exposure: %w", err)
	}
	in := customeraccount.GateInput{
		Enabled: c.Enabled, Enforcement: c.Enforcement, DefaultLimitPaise: c.DefaultLimitPaise, BlockOnOverdue: c.BlockOnOverdue,
		OverdueGraceDays: c.OverdueGraceDays, Account: acc, ExposurePaise: ex.TotalPaise(), OldestDueOn: ex.OldestDueOn, Today: today,
	}
	view := CustomerAccountView{
		Account: acc, EffectiveTermsDays: customeraccount.ResolveTerms(nil, acc, c.DefaultTermsDays), EffectiveLimitPaise: c.DefaultLimitPaise,
		DefaultTermsDays: c.DefaultTermsDays, DefaultLimitPaise: c.DefaultLimitPaise,
		ExposurePaise: ex.TotalPaise(), OverduePaise: ex.OverduePaise, OldestDueOn: ex.OldestDueOn, State: customeraccount.StateOf(in),
	}
	if acc.LimitPaise() != nil {
		view.EffectiveLimitPaise = *acc.LimitPaise()
	}
	one := []CustomerAccountView{view}
	if err := fill(ctx, h.customers, q.TenantID, one,
		func(*CustomerAccountView) string { return q.CustomerLeadID },
		func(v *CustomerAccountView, k leadcontact.Contact) { v.CustomerName = k.Name }); err != nil {
		return CustomerAccountView{}, fmt.Errorf("orders get_customer_account: %w", err)
	}
	return one[0], nil
}
