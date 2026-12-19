package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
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
	// ExposurePaise is what the limit is judged by: the open bills gross plus the orders confirmed but not yet owed on a
	// bill, less CreditToApplyPaise (what stands to the customer's credit and is not applied yet; it also covers the
	// overdue part before the account reads overdue).
	ExposurePaise      int64
	CreditToApplyPaise int64
	OverduePaise       int64
	OldestDueOn        *time.Time
	State              customeraccount.State
}

// CustomerAccountRow is one customer of the Payments > Customers list: what they owe on open invoices
// (and how much of it is past due, from the oldest due date), and their account (nil terms or limit =
// the company default; Version 0 = never set).
type CustomerAccountRow struct {
	CustomerLeadID string
	CustomerName   string
	// OutstandingPaise is the net balance: the open bills less the credit to apply (negative: the customer is in credit).
	OutstandingPaise int64
	// CreditToApplyPaise is what stands to the customer's credit and is not yet applied: receipts on account and
	// receivables below zero (orders.customer_credit_to_apply_paise).
	CreditToApplyPaise int64
	OverduePaise       int64
	OldestDueOn        *time.Time
	TermsDays          *int
	LimitPaise         *int64
	Hold               string
	HoldReason         string
	Version            int64
	// EffectiveTermsDays and EffectiveLimitPaise are what applies (the account's, else the company's).
	EffectiveTermsDays  int
	EffectiveLimitPaise int64
	// SortDueOn is the keyset value (the oldest open due date; the far future for a customer who owes nothing).
	SortDueOn time.Time
}

// CustomerAccountFilter narrows the list to a lead scope.
type CustomerAccountFilter struct {
	RestrictToLeads bool
	LeadIDs         []string
	// OverdueBefore is the first due date that is not overdue (today less the company's grace days).
	OverdueBefore time.Time
}

// CustomerAccountLister reads the customers list (one row more than the page, for HasMore).
type CustomerAccountLister interface {
	ListAccounts(ctx context.Context, tenantID tenant.ID, f CustomerAccountFilter, cursor pagination.Cursor, limit int) ([]CustomerAccountRow, error)
}

// ListCustomerAccountsQuery is GET /orders/customer-accounts: the customers the caller may see who owe
// something or have an account, longest overdue first.
type ListCustomerAccountsQuery struct {
	TenantID tenant.ID
	Cursor   pagination.Cursor
	PageSize int
	Scope    leadscope.Scope
}

// ListCustomerAccountsHandler reads one page of the customers list.
type ListCustomerAccountsHandler struct {
	rows      CustomerAccountLister
	leads     LeadSource
	customers customerNames
	policy    PolicyReader
	now       func() time.Time
}

// NewListCustomerAccountsHandler wires the handler (WithPolicy required: the business date, the grace
// days and the defaults come from it).
func NewListCustomerAccountsHandler(rows CustomerAccountLister, leads LeadSource, opts ...Option) ListCustomerAccountsHandler {
	if rows == nil || leads == nil {
		panic("query: NewListCustomerAccountsHandler rows and leads required")
	}
	st := newSettings(opts)
	if st.policy == nil {
		panic("query: NewListCustomerAccountsHandler needs WithPolicy")
	}
	return ListCustomerAccountsHandler{rows: rows, leads: leads, customers: customerNames{st.customers}, policy: st.policy, now: st.now}
}

// Handle reads the page under the caller's lead scope (ADR 0075/0076): a restricted scope that sees no
// lead is an empty page.
func (h ListCustomerAccountsHandler) Handle(ctx context.Context, q ListCustomerAccountsQuery) (pagination.Page[CustomerAccountRow], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[CustomerAccountRow]{}, errors.New("orders list_customer_accounts: tenant id required")
	}
	p, err := h.policy.ReadPolicy(ctx, q.TenantID)
	if err != nil {
		return pagination.Page[CustomerAccountRow]{}, fmt.Errorf("orders list_customer_accounts: policy: %w", err)
	}
	leadIDs, restricted, err := leadIDsInScope(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID))
	if err != nil {
		return pagination.Page[CustomerAccountRow]{}, fmt.Errorf("orders list_customer_accounts: %w", err)
	}
	if restricted && len(leadIDs) == 0 {
		return pagination.Page[CustomerAccountRow]{Items: []CustomerAccountRow{}}, nil
	}
	// policy-reads: credit.overdue_grace_days
	c := p.Policy.Credit
	cutoff := customeraccount.OverdueCutoff(h.now(), p.Policy.Expiry.BusinessDayUTCOffsetMinutes, c.OverdueGraceDays)
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.rows.ListAccounts(ctx, q.TenantID, CustomerAccountFilter{
		RestrictToLeads: restricted, LeadIDs: leadIDs, OverdueBefore: cutoff,
	}, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[CustomerAccountRow]{}, fmt.Errorf("orders list_customer_accounts: %w", err)
	}
	for i := range rows {
		rows[i].EffectiveTermsDays, rows[i].EffectiveLimitPaise = c.DefaultTermsDays, c.DefaultLimitPaise
		if rows[i].TermsDays != nil {
			rows[i].EffectiveTermsDays = *rows[i].TermsDays
		}
		if rows[i].LimitPaise != nil {
			rows[i].EffectiveLimitPaise = *rows[i].LimitPaise
		}
	}
	if err := fill(ctx, h.customers, q.TenantID, rows,
		func(v *CustomerAccountRow) string { return v.CustomerLeadID },
		func(v *CustomerAccountRow, k leadcontact.Contact) { v.CustomerName = k.Name }); err != nil {
		return pagination.Page[CustomerAccountRow]{}, fmt.Errorf("orders list_customer_accounts: %w", err)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListOrdersCustomerAccounts, q.TenantID), func(v CustomerAccountRow) pagination.Cursor {
		return pagination.Cursor{SortValue: v.SortDueOn, ID: v.CustomerLeadID}
	})
	if err != nil {
		return pagination.Page[CustomerAccountRow]{}, err
	}
	if page.Items == nil {
		page.Items = []CustomerAccountRow{}
	}
	return page, nil
}

// GetCustomerAccountQuery reads one customer's account under the caller's lead scope.
type GetCustomerAccountQuery struct {
	TenantID       tenant.ID
	CustomerLeadID string
	Scope          leadscope.Scope
}

// GetCustomerAccountHandler reads an account with its exposure.
type GetCustomerAccountHandler struct {
	accounts  CustomerAccountLoader
	exposure  customeraccount.ExposureReader
	leads     LeadSource
	customers customerNames
	policy    PolicyReader
	now       func() time.Time
}

// NewGetCustomerAccountHandler wires the handler (WithPolicy required).
func NewGetCustomerAccountHandler(accounts CustomerAccountLoader, exposure customeraccount.ExposureReader, leads LeadSource, opts ...Option) GetCustomerAccountHandler {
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
	found, visible, err := LeadAccess(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), q.CustomerLeadID)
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
	acc, err := h.accounts.GetByID(ctx, q.TenantID, q.CustomerLeadID)
	if err != nil {
		return CustomerAccountView{}, fmt.Errorf("orders get_customer_account: %w", err)
	}
	// policy-reads: credit.enabled credit.enforcement credit.default_limit_paise credit.block_on_overdue credit.overdue_grace_days
	c := p.Policy.Credit
	cutoff := customeraccount.OverdueCutoff(h.now(), p.Policy.Expiry.BusinessDayUTCOffsetMinutes, c.OverdueGraceDays)
	ex, err := h.exposure.Exposure(ctx, q.TenantID, q.CustomerLeadID, cutoff)
	if err != nil {
		return CustomerAccountView{}, fmt.Errorf("orders get_customer_account: exposure: %w", err)
	}
	in := customeraccount.GateInput{
		Enabled: c.Enabled, Enforcement: c.Enforcement, DefaultLimitPaise: c.DefaultLimitPaise, BlockOnOverdue: c.BlockOnOverdue,
		Account: acc, ExposurePaise: ex.TotalPaise(), OverduePaise: ex.OverduePaise, CreditToApplyPaise: ex.CreditToApplyPaise,
	}
	view := CustomerAccountView{
		Account: acc, EffectiveTermsDays: customeraccount.ResolveTerms(nil, acc, c.DefaultTermsDays), EffectiveLimitPaise: c.DefaultLimitPaise,
		DefaultTermsDays: c.DefaultTermsDays, DefaultLimitPaise: c.DefaultLimitPaise,
		ExposurePaise: ex.TotalPaise(), CreditToApplyPaise: ex.CreditToApplyPaise, OverduePaise: ex.OverduePaise, OldestDueOn: ex.OldestDueOn,
		State: customeraccount.StateOf(in),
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
