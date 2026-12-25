package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
)

const (
	errCodeInvalidSlipID         = "invalid_deposit_slip_id"
	errCodeSlipNotFound          = "deposit_slip_not_found"
	errCodeSlipNotDraft          = "deposit_slip_not_draft"
	errCodeBankAccountNotFound   = "bank_account_not_found"
	errCodeBankAccountInactive   = "bank_account_inactive"
	errCodeChequeNotInHand       = "cheque_not_in_hand"
	errCodeChequeOnOpenSlip      = "cheque_on_open_slip"
	errCodeInvalidBankAccountID  = "invalid_bank_account_id"
	errCodeInvalidChequeIDInBody = "invalid_cheque_id"
	errCodeExceptNotOnSlip       = "except_cheque_not_on_slip"
)

// DepositSlipChequeDto is a cheque on a slip.
type DepositSlipChequeDto struct {
	ChequeID    string `json:"cheque_id"`
	Number      string `json:"number"`
	DraweeBank  string `json:"drawee_bank"`
	DrawerName  string `json:"drawer_name"`
	ChequeDate  string `json:"cheque_date"`
	State       string `json:"state"`
	AmountPaise int64  `json:"amount_paise"`
}

// DepositSlipDto is a bank deposit slip. The list carries no `cheques`; the detail does.
type DepositSlipDto struct {
	ID            string                 `json:"id"`
	NumberDisplay string                 `json:"number_display"`
	BankAccountID string                 `json:"bank_account_id"`
	BankLabel     string                 `json:"bank_label"`
	State         string                 `json:"state"`
	DepositOn     *string                `json:"deposit_on"`
	ChequeCount   int                    `json:"cheque_count"`
	TotalPaise    int64                  `json:"total_paise"`
	CreatedAt     time.Time              `json:"created_at"`
	UpdatedAt     time.Time              `json:"updated_at"`
	Cheques       []DepositSlipChequeDto `json:"cheques,omitzero"`
}

// ListDepositSlipsResponse is the keyset envelope of GET /orders/deposit-slips.
type ListDepositSlipsResponse struct {
	Items      []DepositSlipDto `json:"items"`
	HasMore    bool             `json:"has_more"`
	NextCursor string           `json:"next_cursor,omitempty"`
	// Sort is the sort the list applied (ADR 0089).
	Sort string `json:"sort"`
}

// CreateDepositSlipRequest is the body of POST /orders/deposit-slips.
type CreateDepositSlipRequest struct {
	BankAccountID string   `json:"bank_account_id"`
	ChequeIDs     []string `json:"cheque_ids"`
}

// SetDepositSlipChequesRequest is the body of PUT /orders/deposit-slips/{slipId}/cheques.
type SetDepositSlipChequesRequest struct {
	ChequeIDs []string `json:"cheque_ids"`
}

// DepositSlipDayRequest is the body of POST /orders/deposit-slips/{slipId}/deposits (deposit_on) and
// /clearances (cleared_on, except_cheque_ids). A missing date is the business date.
type DepositSlipDayRequest struct {
	DepositOn       string   `json:"deposit_on,omitzero"`
	ClearedOn       string   `json:"cleared_on,omitzero"`
	ExceptChequeIDs []string `json:"except_cheque_ids,omitzero"`
}

func slipToDto(v query.DepositSlipView) DepositSlipDto {
	out := DepositSlipDto{
		ID: v.ID, NumberDisplay: v.NumberDisplay, BankAccountID: v.BankAccountID, BankLabel: v.BankLabel, State: v.State,
		DepositOn: dateStr(v.DepositOn), ChequeCount: v.ChequeCount, TotalPaise: v.TotalPaise, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
	}
	for _, c := range v.Cheques {
		out.Cheques = append(out.Cheques, DepositSlipChequeDto{
			ChequeID: c.ChequeID, Number: c.Number, DraweeBank: c.DraweeBank, DrawerName: c.DrawerName,
			ChequeDate: c.ChequeDate.Format(dateLayout), State: c.State, AmountPaise: c.AmountPaise,
		})
	}
	return out
}

func parseSlipID(w http.ResponseWriter, r *http.Request) (depositslip.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("slipId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidSlipID, "slipId must be a UUID")
		return "", false
	}
	return depositslip.ID(id), true
}

// canonicalIDs checks every id of a body list is a UUID and returns them canonical.
func canonicalIDs(w http.ResponseWriter, field string, raw []string) ([]string, bool) {
	out := make([]string, len(raw))
	for i, s := range raw {
		id, ok := authn.CanonicalID(s)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidChequeIDInBody, field+" must be UUIDs")
			return nil, false
		}
		out[i] = id
	}
	return out, true
}

func mapSlipError(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	switch {
	case errors.Is(err, depositslip.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeSlipNotFound, "")
	case errors.Is(err, depositslip.ErrNotDraft):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeSlipNotDraft, "")
	case errors.Is(err, depositslip.ErrChequeOnOpenSlip):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeChequeOnOpenSlip, "")
	case errors.Is(err, command.ErrChequeNotInHand):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeChequeNotInHand, "")
	case errors.Is(err, command.ErrBankAccountNotFound):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeBankAccountNotFound, "")
	case errors.Is(err, command.ErrBankAccountInactive):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeBankAccountInactive, "")
	case errors.Is(err, command.ErrExceptNotOnSlip):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeExceptNotOnSlip, "")
	case errors.Is(err, depositslip.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
	default:
		mapChequeError(w, log, r, op, err) // not due, stale, invalid transition, anything else
	}
}

func readSlip(ctx context.Context, a app.Application, tid tenancy.ID, id depositslip.ID) (DepositSlipDto, error) {
	v, err := a.Queries.GetDepositSlip.Handle(ctx, query.GetDepositSlipQuery{TenantID: tid, SlipID: id})
	return slipToDto(v), err
}

func answerSlip(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id depositslip.ID, op string, status int, cmdErr error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[DepositSlipDto]{
		Log: log, What: "orders: read deposit slip after " + op, Status: status, CreatedID: id.String(), Err: cmdErr,
		MapErr: func(w http.ResponseWriter, err error) { mapSlipError(w, log, r, op, err) },
		// slips are gated by orders.cheques.reconcile on every route: the writer may always read
		Read:      func(ctx context.Context) (DepositSlipDto, error) { return readSlip(ctx, a, tid, id) },
		Hidden:    func(err error) bool { return errors.Is(err, depositslip.ErrNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

func handleListDepositSlips(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, ok := depositSlipsListRequest(w, r, log)
		if !ok {
			return
		}
		page, err := a.Queries.ListDepositSlips.Handle(r.Context(), q)
		if err != nil {
			internal(w, log, r, "list deposit slips", err)
			return
		}
		out := ListDepositSlipsResponse{Items: make([]DepositSlipDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: query.DepositSlipSort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, slipToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleGetDepositSlip(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseSlipID(w, r)
		if !ok {
			return
		}
		dto, err := readSlip(r.Context(), a, tid, id)
		if err != nil {
			mapSlipError(w, log, r, "get deposit slip", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

func handleCreateDepositSlip(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		var req CreateDepositSlipRequest
		if !decode(w, r, &req) {
			return
		}
		bank, ok := authn.CanonicalID(req.BankAccountID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBankAccountID, "bank_account_id must be a UUID")
			return
		}
		cheques, ok := canonicalIDs(w, "cheque_ids", req.ChequeIDs)
		if !ok {
			return
		}
		id, err := a.Commands.CreateDepositSlip.Handle(r.Context(), command.CreateDepositSlipCommand{TenantID: tid, BankAccountID: bank, ChequeIDs: cheques, By: actor})
		answerSlip(w, log, r, a, tid, id, "create deposit slip", http.StatusCreated, err)
	})
}

// slipWrite is the shell the writes on one slip share: caller, slip id, body.
func slipWrite[Req any](log *slog.Logger, a app.Application, op string, run func(ctx context.Context, w http.ResponseWriter, tid tenancy.ID, id depositslip.ID, by memberid.ID, req Req) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseSlipID(w, r)
		if !ok {
			return
		}
		var req Req
		if r.ContentLength != 0 && !decode(w, r, &req) {
			return
		}
		err := run(r.Context(), w, tid, id, actor, req)
		if errors.Is(err, errAnswered) {
			return
		}
		answerSlip(w, log, r, a, tid, id, op, http.StatusOK, err)
	})
}

func handleSetDepositSlipCheques(log *slog.Logger, a app.Application) http.Handler {
	return slipWrite(log, a, "set deposit slip cheques", func(ctx context.Context, w http.ResponseWriter, tid tenancy.ID, id depositslip.ID, _ memberid.ID, req SetDepositSlipChequesRequest) error {
		cheques, ok := canonicalIDs(w, "cheque_ids", req.ChequeIDs)
		if !ok {
			return errAnswered
		}
		return a.Commands.SetDepositSlipCheques.Handle(ctx, command.SetDepositSlipChequesCommand{TenantID: tid, SlipID: id, ChequeIDs: cheques})
	})
}

func handleDepositSlip(log *slog.Logger, a app.Application) http.Handler {
	return slipWrite(log, a, "deposit slip", func(ctx context.Context, w http.ResponseWriter, tid tenancy.ID, id depositslip.ID, _ memberid.ID, req DepositSlipDayRequest) error {
		on, ok := parseDate(w, "deposit_on", req.DepositOn)
		if !ok {
			return errAnswered
		}
		return a.Commands.DepositSlip.Handle(ctx, command.DepositSlipCommand{TenantID: tid, SlipID: id, On: on})
	})
}

func handleClearDepositSlip(log *slog.Logger, a app.Application) http.Handler {
	return slipWrite(log, a, "clear deposit slip", func(ctx context.Context, w http.ResponseWriter, tid tenancy.ID, id depositslip.ID, by memberid.ID, req DepositSlipDayRequest) error {
		on, ok := parseDate(w, "cleared_on", strings.TrimSpace(req.ClearedOn))
		if !ok {
			return errAnswered
		}
		except, ok := canonicalIDs(w, "except_cheque_ids", req.ExceptChequeIDs)
		if !ok {
			return errAnswered
		}
		return a.Commands.ClearDepositSlip.Handle(ctx, command.ClearDepositSlipCommand{TenantID: tid, SlipID: id, On: on, ExceptChequeIDs: except, By: by})
	})
}

// errAnswered tells slipWrite the body check already wrote its 400.
var errAnswered = errors.New("deposit slip: request already answered")

// depositSlipsListRequest reads the slips list's parameters; false when it has answered.
func depositSlipsListRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger) (query.ListDepositSlipsPageQuery, bool) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return query.ListDepositSlipsPageQuery{}, false
	}
	q, ok := parseDepositSlipList(w, r, log, pagination.BindTenant(pagination.ListOrdersDepositSlips, tid))
	q.TenantID = tid
	return q, ok
}
