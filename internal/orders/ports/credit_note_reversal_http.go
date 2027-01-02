package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
)

// handleReverseCreditNote is POST /orders/credit-notes/{creditNoteId}/reversals: 201 the customer debit note, or 202
// when the returned goods must first leave stock. The scope is the GET's.
func handleReverseCreditNote(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, _, ok := visibleCreditNote(w, log, r, a, "reverse credit note")
		if !ok {
			return
		}
		var req ReverseCreditNoteRequest
		if !decode(w, r, &req) {
			return
		}
		by, _, ok := actorTenant(w, r)
		if !ok {
			return
		}
		_, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		c, _ := authn.ClaimsFromContext(r.Context())
		res, err := a.Commands.ReverseCreditNote.Handle(r.Context(), command.ReverseCreditNoteCommand{
			TenantID: tid, CreditNoteID: id, Reason: req.Reason, ReversedBy: by, ReversedByOperatorPersonID: operator,
			// an operator's SuperAdmin authority is on the acting claim
			SuperAdmin: c.IsSuperUser || (c.Act != nil && c.Act.SuperUser),
		})
		switch {
		case errors.Is(err, command.ErrSuperAdminRequired):
			httpanswer.WriteProblem(w, http.StatusForbidden, errCodeSuperAdminRequired, command.ErrSuperAdminRequired.Error())
		case errors.Is(err, creditnote.ErrNotReversible):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeCreditNoteNotReversible, creditnote.ErrNotReversible.Error())
		case errors.Is(err, creditnote.ErrAlreadyReversed):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeCreditNoteAlreadyReversed, creditnote.ErrAlreadyReversed.Error())
		case errors.Is(err, creditnote.ErrRestockPending):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeCreditNoteGoodsPending, creditnote.ErrRestockPending.Error())
		case errors.Is(err, creditnote.ErrReversalPending):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeCreditNoteGoodsPending, creditnote.ErrReversalPending.Error())
		case errors.Is(err, textlimit.ErrInvalid):
			te, _ := textlimit.Of(err)
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
		case errors.Is(err, creditnote.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeCreditNoteInvalid, err.Error())
		case err != nil:
			internal(w, log, r, "reverse credit note", err)
		case res.Waiting:
			httpanswer.WriteJSON(w, http.StatusAccepted, ReverseCreditNoteResponse{Waiting: true})
		default:
			httpanswer.WriteJSON(w, http.StatusCreated, ReverseCreditNoteResponse{DebitNoteID: res.DebitNoteID.String(), NumberDisplay: res.NumberDisplay})
		}
	})
}

func handleRetryCreditNoteReversal(log *slog.Logger, a app.Application) http.Handler {
	return actOnWaitingReversal(log, a, "retry credit note reversal", func(ctx context.Context, c command.ReversalWaitCommand) error {
		return a.Commands.ResendCreditNoteReversal.Handle(ctx, c)
	})
}

func handleAbandonCreditNoteReversal(log *slog.Logger, a app.Application) http.Handler {
	return actOnWaitingReversal(log, a, "abandon credit note reversal", func(ctx context.Context, c command.ReversalWaitCommand) error {
		return a.Commands.AbandonCreditNoteReversal.Handle(ctx, c)
	})
}

// actOnWaitingReversal runs one way out of a reversal's wait and answers the note as it reads afterwards.
func actOnWaitingReversal(log *slog.Logger, a app.Application, op string, act func(context.Context, command.ReversalWaitCommand) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, _, ok := visibleCreditNote(w, log, r, a, op)
		if !ok {
			return
		}
		by, _, ok := actorTenant(w, r)
		if !ok {
			return
		}
		err := act(r.Context(), command.ReversalWaitCommand{TenantID: tid, CreditNoteID: id, By: by})
		switch {
		case errors.Is(err, command.ErrNothingPending):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeNotPending, "the note is not waiting for its goods to leave stock")
			return
		case err != nil:
			internal(w, log, r, op, err)
			return
		}
		if _, _, v, ok := visibleCreditNote(w, log, r, a, op); ok {
			httpanswer.WriteJSON(w, http.StatusOK, creditNoteDetailToDto(v))
		}
	})
}
