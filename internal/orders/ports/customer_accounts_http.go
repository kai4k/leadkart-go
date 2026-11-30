package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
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
	errCodeTermsNeedManage         = "credit_terms_need_manage"
	errCodeCreditOverrideDenied    = "credit_override_denied"
)

// CustomerAccountDto is a customer's credit account and the position the gate judges it by. A null
// terms_days or limit_paise means the company default (the effective_* fields say what applies).
type CustomerAccountDto struct {
	CustomerLeadID      string  `json:"customer_lead_id"`
	CustomerName        string  `json:"customer_name"`
	TermsDays           *int    `json:"terms_days"`
	EffectiveTermsDays  int     `json:"effective_terms_days"`
	LimitPaise          *int64  `json:"limit_paise"`
	EffectiveLimitPaise int64   `json:"effective_limit_paise"`
	DefaultTermsDays    int     `json:"default_terms_days"`
	DefaultLimitPaise   int64   `json:"default_limit_paise"`
	Hold                string  `json:"hold"`
	HoldReason          string  `json:"hold_reason"`
	Version             int64   `json:"version"`
	ExposurePaise       int64   `json:"exposure_paise"`
	OverduePaise        int64   `json:"overdue_paise"`
	OldestDueOn         *string `json:"oldest_due_on"`
	State               string  `json:"state"`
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
}

func customerAccountToDto(v query.CustomerAccountView) CustomerAccountDto {
	a := v.Account
	return CustomerAccountDto{
		CustomerLeadID: a.LeadID(), CustomerName: v.CustomerName, TermsDays: a.TermsDays(), EffectiveTermsDays: v.EffectiveTermsDays,
		LimitPaise: a.LimitPaise(), EffectiveLimitPaise: v.EffectiveLimitPaise,
		DefaultTermsDays: v.DefaultTermsDays, DefaultLimitPaise: v.DefaultLimitPaise, Hold: string(a.Hold()), HoldReason: a.HoldReason(),
		Version: a.Version(), ExposurePaise: v.ExposurePaise, OverduePaise: v.OverduePaise, OldestDueOn: dateStr(v.OldestDueOn),
		State: string(v.State),
	}
}

func parseLeadID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id, ok := authn.CanonicalID(r.PathValue("leadId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidLeadID, "leadId must be a UUID")
		return "", false
	}
	return id, true
}

func readCustomerAccount(ctx context.Context, a app.Application, tid tenant.ID, leadID string) (query.CustomerAccountView, error) {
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
			ExpectedVersion: req.ExpectedVersion, By: actor,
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
