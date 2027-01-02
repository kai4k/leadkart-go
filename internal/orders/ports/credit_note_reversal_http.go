package ports

import (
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
