package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

const (
	errCodeInvalidLeadID           = "invalid_lead_id"
	errCodeCustomerAccountNotFound = "customer_account_not_found"
	errCodeVersionConflict         = "version_conflict"
	errCodeCreditHold              = "credit_hold"
	errCodeAdvanceNotMet           = "advance_not_met"
	errCodeBelowAdvance            = "below_advance"
	errCodeTermsNeedManage         = "credit_terms_need_manage"
	errCodeCreditOverrideDenied    = "credit_override_denied"
)

// CustomerAccountDto is a customer's credit account and the position the gate judges it by. A null
// terms_days or limit_paise means the company default (the effective_* fields say what applies).
type CustomerAccountDto struct {
	CustomerLeadID      string `json:"customer_lead_id"`
	CustomerName        string `json:"customer_name"`
	TermsDays           *int   `json:"terms_days"`
	EffectiveTermsDays  int    `json:"effective_terms_days"`
	LimitPaise          *int64 `json:"limit_paise"`
	EffectiveLimitPaise int64  `json:"effective_limit_paise"`
	DefaultTermsDays    int    `json:"default_terms_days"`
	DefaultLimitPaise   int64  `json:"default_limit_paise"`
	Hold                string `json:"hold"`
	HoldReason          string `json:"hold_reason"`
	Version             int64  `json:"version"`
	// ExposurePaise is what the limit is judged by: the open bills plus the orders confirmed but not yet owed on a bill,
	// less CreditToApplyPaise (negative when the credit is more). The credit to apply also covers OverduePaise (the
	// open bills past due, bill-wise) before the account reads overdue.
	ExposurePaise      int64   `json:"exposure_paise"`
	UnbilledPaise      int64   `json:"unbilled_paise"`
	CreditToApplyPaise int64   `json:"credit_to_apply_paise"`
	OverduePaise       int64   `json:"overdue_paise"`
	OldestDueOn        *string `json:"oldest_due_on"`
	State              string  `json:"state"`
	// PriceTier is the rate the customer buys at (ptr or pts).
	PriceTier string `json:"price_tier"`
}

// CustomerAccountRowDto is one row of GET /orders/customer-accounts: what the customer owes on open
// invoices (overdue_paise is the part past due after the company's grace days; oldest_due_on the oldest
// open due date) and their account (a null terms_days / limit_paise = the company default; version 0 =
// never set; hold auto|on|off). The credit state and the unbilled exposure are on the single read.
type CustomerAccountRowDto struct {
	CustomerLeadID string `json:"customer_lead_id"`
	CustomerName   string `json:"customer_name"`
	// OutstandingPaise is the net balance: open bills less the credit to apply (negative: in credit).
	OutstandingPaise    int64   `json:"outstanding_paise"`
	CreditToApplyPaise  int64   `json:"credit_to_apply_paise"`
	OverduePaise        int64   `json:"overdue_paise"`
	OldestDueOn         *string `json:"oldest_due_on"`
	TermsDays           *int    `json:"terms_days"`
	EffectiveTermsDays  int     `json:"effective_terms_days"`
	LimitPaise          *int64  `json:"limit_paise"`
	EffectiveLimitPaise int64   `json:"effective_limit_paise"`
	Hold                string  `json:"hold"`
	HoldReason          string  `json:"hold_reason"`
	Version             int64   `json:"version"`
}

// ListCustomerAccountsResponse is the keyset page of GET /orders/customer-accounts.
type ListCustomerAccountsResponse struct {
	Items      []CustomerAccountRowDto `json:"items"`
	HasMore    bool                    `json:"has_more"`
	NextCursor string                  `json:"next_cursor"`
	Sort       string                  `json:"sort"`
}

// SetCustomerAccountRequest is the body of PUT /orders/customer-accounts/{leadId}: the whole new
// setting (a null terms_days or limit_paise restores the company default).
type SetCustomerAccountRequest struct {
	TermsDays       *int   `json:"terms_days"`
	LimitPaise      *int64 `json:"limit_paise"`
	Hold            string `json:"hold"`
	HoldReason      string `json:"hold_reason,omitzero"`
	Reason          string `json:"reason"`
	ExpectedVersion int64  `json:"expected_version"`
	// PriceTier is ptr or pts; left out, the account keeps its tier.
	PriceTier string `json:"price_tier,omitzero"`
}

func customerAccountToDto(v query.CustomerAccountView) CustomerAccountDto {
	a := v.Account
	return CustomerAccountDto{
		CustomerLeadID: a.LeadID(), CustomerName: v.CustomerName, TermsDays: a.TermsDays(), EffectiveTermsDays: v.EffectiveTermsDays,
		LimitPaise: a.LimitPaise(), EffectiveLimitPaise: v.EffectiveLimitPaise,
		DefaultTermsDays: v.DefaultTermsDays, DefaultLimitPaise: v.DefaultLimitPaise, Hold: string(a.Hold()), HoldReason: a.HoldReason(),
		Version: a.Version(), ExposurePaise: v.ExposurePaise, UnbilledPaise: v.UnbilledPaise, CreditToApplyPaise: v.CreditToApplyPaise, OverduePaise: v.OverduePaise,
		OldestDueOn: dateStr(v.OldestDueOn),
		State:       string(v.State),
		PriceTier:   a.PriceTier(),
	}
}

// handleListCustomerAccounts answers GET /orders/customer-accounts: the Payments > Customers list (the
// customers in the caller's lead scope who owe something or whose account was set), longest overdue first.
func handleListCustomerAccounts(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list, ok := customerAccountsListRequest(w, r, log, a)
		if !ok {
			return
		}
		page, err := a.Queries.ListCustomerAccounts.Handle(r.Context(), list)
		if err != nil {
			if errors.Is(err, query.ErrCustomerSearchTooBroad) {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooBroad, "too many customers match: type more")
				return
			}
			internal(w, log, r, "list customer accounts", err)
			return
		}
		out := ListCustomerAccountsResponse{Items: make([]CustomerAccountRowDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: list.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, CustomerAccountRowDto{
				CustomerLeadID: v.CustomerLeadID, CustomerName: v.CustomerName, OutstandingPaise: v.OutstandingPaise, CreditToApplyPaise: v.CreditToApplyPaise,
				OverduePaise: v.OverduePaise,
				OldestDueOn:  dateStr(v.OldestDueOn), TermsDays: v.TermsDays, EffectiveTermsDays: v.EffectiveTermsDays,
				LimitPaise: v.LimitPaise, EffectiveLimitPaise: v.EffectiveLimitPaise, Hold: v.Hold, HoldReason: v.HoldReason, Version: v.Version,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// customerAccountsListRequest reads one request of the customers list as its caller, scope applied: the
// list's and its export's.
func customerAccountsListRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (query.ListCustomerAccountsQuery, bool) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return query.ListCustomerAccountsQuery{}, false
	}
	list, ok := parseCustomerAccountList(w, r, log, pagination.BindTenant(pagination.ListOrdersCustomerAccounts, tid))
	if !ok {
		return list, false
	}
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, "list customer accounts: resolve scope", err)
		return list, false
	}
	list.TenantID, list.Scope = tid, scope
	return list, true
}

func parseLeadID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id, ok := authn.CanonicalID(r.PathValue("leadId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidLeadID, "leadId must be a UUID")
		return "", false
	}
	return id, true
}

func readCustomerAccount(ctx context.Context, a app.Application, tid tenancy.ID, leadID string) (query.CustomerAccountView, error) {
	scope, err := orderScope(ctx, a)
	if err != nil {
		return query.CustomerAccountView{}, err
	}
	return a.Queries.GetCustomerAccount.Handle(ctx, query.GetCustomerAccountQuery{TenantID: tid, CustomerLeadID: leadID, Scope: scope})
}

func mapCustomerAccountError(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	switch {
	case errors.Is(err, query.ErrCustomerAccountNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeCustomerAccountNotFound, "")
	case errors.Is(err, customeraccount.ErrVersionConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeVersionConflict, "the account changed since you read it")
	case errors.Is(err, customeraccount.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
	default:
		internal(w, log, r, op, err)
	}
}

func handleGetCustomerAccount(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		leadID, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		v, err := readCustomerAccount(r.Context(), a, tid, leadID)
		if err != nil {
			mapCustomerAccountError(w, log, r, "get customer account", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, customerAccountToDto(v))
	})
}

func handleSetCustomerAccount(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		leadID, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		var req SetCustomerAccountRequest
		if !decode(w, r, &req) {
			return
		}
		// the customer must be in the caller's lead scope: 404 before any 409 or 422 (a light probe, RCV-M5)
		scope, err := orderScope(r.Context(), a)
		if err == nil {
			err = a.Queries.GetCustomerAccount.InScope(r.Context(), query.GetCustomerAccountQuery{TenantID: tid, CustomerLeadID: leadID, Scope: scope})
		}
		if err != nil {
			mapCustomerAccountError(w, log, r, "set customer account: scope", err)
			return
		}
		err = a.Commands.SetCustomerAccount.Handle(r.Context(), command.SetCustomerAccountCommand{
			TenantID: tid, CustomerLeadID: leadID, TermsDays: req.TermsDays, LimitPaise: req.LimitPaise,
			Hold: customeraccount.Hold(req.Hold), HoldReason: req.HoldReason, Reason: req.Reason,
			ExpectedVersion: req.ExpectedVersion, By: actor, PriceTier: req.PriceTier,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[CustomerAccountDto]{
			Log: log, What: "orders: read customer account after change", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) {
				mapCustomerAccountError(w, log, r, "set customer account", err)
			},
			MayRead: func(ctx context.Context) bool {
				return authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Payments.Read)
			},
			Read: func(ctx context.Context) (CustomerAccountDto, error) {
				v, rerr := readCustomerAccount(ctx, a, tid, leadID)
				return customerAccountToDto(v), rerr
			},
			Hidden:    func(err error) bool { return errors.Is(err, query.ErrCustomerAccountNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

// handleGetCustomerCredits is GET /orders/customers/{customerLeadId}/credits (apply credit plan 2 T14): what stands to
// the customer's credit, each credit oldest date first, and their sum: its receipts' money on account (not cancelled,
// not pending or held for an order), its opening credits and its overpaid invoices. 400 invalid_id (the path-id rule) for
// an id that is no UUID; 404 lead_not_found for a customer not there or outside the caller's lead scope (ADR 0075).
func handleGetCustomerCredits(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		lead, ok := httpanswer.PathID(w, r, "customerLeadId")
		if !ok {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "get customer credits: scope", err)
			return
		}
		v, err := a.Queries.GetCustomerCredits.Handle(r.Context(), query.GetCustomerCreditsQuery{TenantID: tid, CustomerLeadID: lead, Scope: scope})
		switch {
		case errors.Is(err, query.ErrCustomerNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
			return
		case err != nil:
			internal(w, log, r, "get customer credits", err)
			return
		}
		out := CustomerCreditsDto{CreditToApplyPaise: v.CreditToApplyPaise, Credits: make([]CustomerCreditDto, 0, len(v.Credits))}
		for _, c := range v.Credits {
			out.Credits = append(out.Credits, CustomerCreditDto{SourceKind: string(c.SourceKind), SourceID: c.SourceID, Number: c.Number,
				Date: c.Date.Format(dateLayout), AvailablePaise: c.AvailablePaise, Settling: c.Settling})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
