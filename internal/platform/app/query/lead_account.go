package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// LeadAccountView is a company's marketplace account as every reader needs it: the entitlement, what it has used
// and the wallet. It is the one account read the browse quote, the early purchase refusals, the wallet summary and
// the entitlement screens share (preflight S7); nothing re-derives the block rule.
type LeadAccountView struct {
	Mode           string // "paid" | "complimentary"
	AllowanceTotal *int   // nil: unlimited
	AllowanceUsed  int
	EndsOn         *time.Time // a date, inclusive
	DailyCap       *int
	UsedToday      int // purchases of today (the IST business day)
	BalancePaisa   int64
	CompanyName    string
	CompanySlug    string
	Blocked        string // Block as of now (the IST business day); "" when nothing blocks
}

// Block is why this account may not buy on the IST business day today, as a wire code: "" (nothing blocks),
// "allowance_exhausted", "daily_cap_reached", "entitlement_ended" or "paid_mode_unavailable". It asks the same rule
// the charge applies (leadaccount.Entitlement.Refusal), so the early refusal and the saga never disagree.
func (v LeadAccountView) Block(today time.Time) string {
	e := leadaccount.Entitlement{Mode: leadaccount.PricingMode(v.Mode), AllowanceTotal: v.AllowanceTotal, EndsOn: v.EndsOn, DailyCap: v.DailyCap}
	return leadaccount.CodeOf(e.Refusal(v.AllowanceUsed, v.UsedToday, today))
}

// AllowanceLeft is what the allowance still holds, nil when unlimited.
func (v LeadAccountView) AllowanceLeft() *int {
	if v.AllowanceTotal == nil {
		return nil
	}
	left := max(*v.AllowanceTotal-v.AllowanceUsed, 0)
	return &left
}

// GetLeadAccountQuery names the company.
type GetLeadAccountQuery struct {
	TenantID leadaccount.TenantID
}

// GetLeadAccountHandler reads a company's account. A company with no account row is a paid one with nothing in
// its wallet (the state a new account starts in), never an error.
type GetLeadAccountHandler struct {
	accounts LeadAccountLoader
	now      func() time.Time
}

// NewGetLeadAccountHandler wires the handler.
func NewGetLeadAccountHandler(accounts LeadAccountLoader, now func() time.Time) GetLeadAccountHandler {
	if now == nil {
		panic("query: NewGetLeadAccountHandler now required")
	}
	return GetLeadAccountHandler{accounts: accounts, now: now}
}

// Handle answers the company's account as of now.
func (h GetLeadAccountHandler) Handle(ctx context.Context, q GetLeadAccountQuery) (LeadAccountView, error) {
	a, err := h.accounts.GetByTenant(ctx, q.TenantID)
	switch {
	case errors.Is(err, leadaccount.ErrNotFound):
		return LeadAccountView{Mode: string(leadaccount.ModePaid), Blocked: leadaccount.CodePaidModeUnavailable}, nil
	case err != nil:
		return LeadAccountView{}, fmt.Errorf("get lead account: %w", err)
	}
	e := a.Entitlement()
	return LeadAccountView{
		Mode: string(e.Mode), AllowanceTotal: e.AllowanceTotal, AllowanceUsed: a.AllowanceUsed(), EndsOn: e.EndsOn,
		DailyCap: e.DailyCap, UsedToday: a.UsedTodayAt(h.now()), BalancePaisa: a.BalancePaisa(),
		CompanyName: a.CompanyName(), CompanySlug: a.CompanySlug(),
		Blocked: leadaccount.CodeOf(e.Refusal(a.AllowanceUsed(), a.UsedTodayAt(h.now()), leadaccount.BusinessDay(h.now()))),
	}, nil
}
