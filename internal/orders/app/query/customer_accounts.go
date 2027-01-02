package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
	ExposurePaise int64
	// UnbilledPaise is the part of ExposurePaise ordered and not yet billed: not owed yet.
	UnbilledPaise      int64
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

// The customers list's orders (ADR 0089): the oldest open due date first (the default), or the largest
// net outstanding first.
var (
	CustomerAccountSort     = listquery.Sort{Key: "oldest_due", Dir: listquery.Asc}
	CustomerOutstandingSort = listquery.Sort{Key: "outstanding", Dir: listquery.Desc}
)

// CustomerAccountFilter narrows the list to a lead scope.
type CustomerAccountFilter struct {
	// ByOutstanding orders by net outstanding, largest first, instead of by oldest open due date.
	ByOutstanding   bool
	RestrictToLeads bool
	LeadIDs         []string
	// OverdueBefore is the first due date that is not overdue (today less the company's grace days).
	OverdueBefore time.Time
	// Hold is the account's hold (auto when it has none); "" is any.
	Hold string
	// OverLimit keeps the customers owing (net of credit) more than their limit, their own else DefaultLimitPaise.
	OverLimit         bool
	DefaultLimitPaise int64
	// HasOverdue keeps the customers with a bill past due.
	HasOverdue bool
}

// CustomerAccountLister reads the customers list (one row more than the page, for HasMore) and counts it
// (no further than limit).
type CustomerAccountLister interface {
	ListAccounts(ctx context.Context, tenantID tenancy.ID, f CustomerAccountFilter, cursor pagination.Cursor, limit int) ([]CustomerAccountRow, error)
	CountAccounts(ctx context.Context, tenantID tenancy.ID, f CustomerAccountFilter, limit int) (int, error)
}

// ListCustomerAccountsQuery is GET /orders/customer-accounts: the customers the caller may see who owe
// something or have an account, longest overdue first.
type ListCustomerAccountsQuery struct {
	TenantID tenancy.ID
	Cursor   pagination.Cursor
	PageSize int
	Scope    leadscope.Scope
	// Search, Owners, Hold, OverLimit and HasOverdue are the list's filters ([CustomerAccountFilter]).
	Search     CustomerSearch
	Owners     listquery.OwnerQuery
	Hold       string
	OverLimit  bool
	HasOverdue bool
	// Sort is the list's order; zero is CustomerAccountSort.
	Sort listquery.Sort
}

// ListCustomerAccountsHandler reads one page of the customers list.
type ListCustomerAccountsHandler struct {
	rows      CustomerAccountLister
	leads     LeadSource
	customers customerNames
	policy    PolicyReader
	team      TeamReader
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
	return ListCustomerAccountsHandler{rows: rows, leads: leads, customers: customerNames{st.customers}, policy: st.policy, team: st.team, now: st.now}
}

// filterOf is the filter the list reads under, and the company's default terms days.
func (h ListCustomerAccountsHandler) filterOf(ctx context.Context, q ListCustomerAccountsQuery) (CustomerAccountFilter, int, error) {
	p, err := h.policy.ReadPolicy(ctx, q.TenantID)
	if err != nil {
		return CustomerAccountFilter{}, 0, fmt.Errorf("policy: %w", err)
	}
	maxMatches := MaxCustomerMatches
	if q.Search.Phone != "" || q.Search.GSTIN != "" {
		maxMatches = MaxContactMatches
	}
	leadIDs, restricted, err := h.customers.ownedSearch(ctx, q.TenantID, q.Search, maxMatches, q.Owners, q.Scope, h.team, h.leads)
	if err != nil {
		return CustomerAccountFilter{}, 0, err
	}
	// policy-reads: credit.overdue_grace_days
	c := p.Policy.Credit
	return CustomerAccountFilter{
		RestrictToLeads: restricted, LeadIDs: leadIDs,
		OverdueBefore: customeraccount.OverdueCutoff(h.now(), p.Policy.Expiry.BusinessDayUTCOffsetMinutes, c.OverdueGraceDays),
		ByOutstanding: q.Sort == CustomerOutstandingSort,
		Hold:          q.Hold, OverLimit: q.OverLimit, DefaultLimitPaise: c.DefaultLimitPaise, HasOverdue: q.HasOverdue,
	}, c.DefaultTermsDays, nil
}

// Count is how many customers q's list holds, counting no further than limit (the export's size check).
func (h ListCustomerAccountsHandler) Count(ctx context.Context, q ListCustomerAccountsQuery, limit int) (int, error) {
	if q.TenantID.IsZero() {
		return 0, errors.New("orders count_customer_accounts: tenant id required")
	}
	f, _, err := h.filterOf(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("orders count_customer_accounts: %w", err)
	}
	if f.RestrictToLeads && len(f.LeadIDs) == 0 {
		return 0, nil
	}
	n, err := h.rows.CountAccounts(ctx, q.TenantID, f, limit)
	if err != nil {
		return 0, fmt.Errorf("orders count_customer_accounts: %w", err)
	}
	return n, nil
}

// Handle reads the page under the caller's lead scope (ADR 0075/0076): a restricted scope that sees no
// lead is an empty page.
func (h ListCustomerAccountsHandler) Handle(ctx context.Context, q ListCustomerAccountsQuery) (pagination.Page[CustomerAccountRow], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[CustomerAccountRow]{}, errors.New("orders list_customer_accounts: tenant id required")
	}
	filter, defaultTerms, err := h.filterOf(ctx, q)
	if err != nil {
		return pagination.Page[CustomerAccountRow]{}, fmt.Errorf("orders list_customer_accounts: %w", err)
	}
	if filter.RestrictToLeads && len(filter.LeadIDs) == 0 {
		return pagination.Page[CustomerAccountRow]{Items: []CustomerAccountRow{}}, nil
	}
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.rows.ListAccounts(ctx, q.TenantID, filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[CustomerAccountRow]{}, fmt.Errorf("orders list_customer_accounts: %w", err)
	}
	for i := range rows {
		rows[i].EffectiveTermsDays, rows[i].EffectiveLimitPaise = defaultTerms, filter.DefaultLimitPaise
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
		if q.Sort == CustomerOutstandingSort {
			return pagination.Cursor{Key: CustomerOutstandingSort.String(), Num: &v.OutstandingPaise, ID: v.CustomerLeadID}
		}
		return pagination.Cursor{Key: CustomerAccountSort.String(), SortValue: v.SortDueOn, ID: v.CustomerLeadID}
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
	TenantID       tenancy.ID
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
		ExposurePaise: ex.TotalPaise(), UnbilledPaise: ex.UnbilledPaise, CreditToApplyPaise: ex.CreditToApplyPaise, OverduePaise: ex.OverduePaise, OldestDueOn: ex.OldestDueOn,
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
