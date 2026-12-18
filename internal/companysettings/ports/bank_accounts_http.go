package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/companysettings/app"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// BankAccountDto is a company bank account. The full account number is write-only: a person reads the
// last four digits.
type BankAccountDto struct {
	ID                  string    `json:"id"`
	Name                string    `json:"name"`
	Bank                string    `json:"bank"`
	Branch              string    `json:"branch"`
	IFSC                string    `json:"ifsc"`
	AccountNumberMasked string    `json:"account_number_masked"`
	Active              bool      `json:"active"`
	Label               string    `json:"label"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// ListBankAccountsResponse is the keyset envelope of GET /company/bank-accounts, newest first.
type ListBankAccountsResponse struct {
	Items      []BankAccountDto `json:"items"`
	HasMore    bool             `json:"has_more"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

// BankAccountRequest is the body of POST /company/bank-accounts and PUT /company/bank-accounts/{id}.
type BankAccountRequest struct {
	Name          string `json:"name"`
	Bank          string `json:"bank"`
	Branch        string `json:"branch"`
	IFSC          string `json:"ifsc"`
	AccountNumber string `json:"account_number"`
}

func bankAccountToDto(v query.BankAccountView) BankAccountDto {
	return BankAccountDto{
		ID: v.ID, Name: v.Name, Bank: v.Bank, Branch: v.Branch, IFSC: v.IFSC, AccountNumberMasked: v.AccountNumberMasked,
		Active: v.Active, Label: v.Label, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
	}
}

func (r BankAccountRequest) fields() bankaccount.Fields {
	return bankaccount.Fields{Name: r.Name, Bank: r.Bank, Branch: r.Branch, IFSC: r.IFSC, AccountNumber: r.AccountNumber}
}

func mapBankAccountError(w http.ResponseWriter, log *slog.Logger, r *http.Request, what string, err error) {
	switch {
	case errors.Is(err, bankaccount.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "bank account not found")
	case errors.Is(err, bankaccount.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error())
	default:
		log.ErrorContext(r.Context(), what+" failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

func handleListBankAccounts(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		q := r.URL.Query()
		cursor, err := pagination.Decode(q.Get("cursor"), pagination.BindTenant(pagination.ListCompanySettingsBankAccounts, effTenant))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "invalid cursor")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		page, err := a.Queries.ListBankAccounts.Handle(r.Context(), query.ListBankAccountsQuery{TenantID: tenant.ID(effTenant), Cursor: cursor, PageSize: size})
		if err != nil {
			mapBankAccountError(w, log, r, "list bank accounts", err)
			return
		}
		out := ListBankAccountsResponse{Items: make([]BankAccountDto, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for i, v := range page.Items {
			out.Items[i] = bankAccountToDto(v)
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func answerBankAccount(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id bankaccount.ID, what string, status int, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[BankAccountDto]{
		Log: log, What: "company settings: read bank account after " + what, Status: status, CreatedID: id.String(), Err: err,
		MapErr: func(w http.ResponseWriter, err error) { mapBankAccountError(w, log, r, what, err) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.CompanySettings.Read) || authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Cheques.Reconcile)
		},
		Read: func(ctx context.Context) (BankAccountDto, error) {
			v, rerr := a.Queries.GetBankAccount.Handle(ctx, query.GetBankAccountQuery{TenantID: tid, ID: id})
			return bankAccountToDto(v), rerr
		},
		Hidden:    func(err error) bool { return errors.Is(err, bankaccount.ErrNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

func handleCreateBankAccount(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, _, ok := scheduleActor(w, r)
		if !ok {
			return
		}
		var req BankAccountRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		id, err := a.Commands.CreateBankAccount.Handle(r.Context(), command.CreateBankAccountCommand{TenantID: tid, Fields: req.fields(), By: actor})
		answerBankAccount(w, log, r, a, tid, id, "create bank account", http.StatusCreated, err)
	})
}

func handleUpdateBankAccount(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, _, _, ok := scheduleActor(w, r)
		if !ok {
			return
		}
		raw, ok := parsePathUUID(w, r, "accountId")
		if !ok {
			return
		}
		var req BankAccountRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		id := bankaccount.ID(raw.String())
		err := a.Commands.UpdateBankAccount.Handle(r.Context(), command.UpdateBankAccountCommand{TenantID: tid, ID: id, Fields: req.fields()})
		answerBankAccount(w, log, r, a, tid, id, "update bank account", http.StatusOK, err)
	})
}

func handleSetBankAccountActive(log *slog.Logger, a app.Application, active bool) http.Handler {
	what := "deactivate bank account"
	if active {
		what = "activate bank account"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, _, _, ok := scheduleActor(w, r)
		if !ok {
			return
		}
		raw, ok := parsePathUUID(w, r, "accountId")
		if !ok {
			return
		}
		id := bankaccount.ID(raw.String())
		err := a.Commands.SetBankAccountActive.Handle(r.Context(), command.SetBankAccountActiveCommand{TenantID: tid, ID: id, Active: active})
		answerBankAccount(w, log, r, a, tid, id, what, http.StatusOK, err)
	})
}
