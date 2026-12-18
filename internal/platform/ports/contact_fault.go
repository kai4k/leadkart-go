package ports

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
)

// writeContactFault answers a failed console command with the answer its error maps to, and reports false for an error the
// console does not know (the caller logs it and answers 500). Every error a console handler can return has its row here;
// contact_fault_test.go lists them all and fails when a new one has none, so a domain error never answers 500 by omission.
// invalidCode is the code of an invalid input the handler's own route names (its 422).
func writeContactFault(w http.ResponseWriter, err error, invalidCode string) bool {
	switch {
	case writeDuplicate(w, err):
	case errors.Is(err, command.ErrContactNotFound), errors.Is(err, query.ErrContactNotFound), errors.Is(err, unverifiedcontact.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeContactNotFound, "")
	case errors.Is(err, unverifiedcontact.ErrDoNotContact):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDoNotContact, "this contact is marked do not contact")
	case errors.Is(err, command.ErrWriteConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeWriteConflict, "a concurrent change conflicted with this one; retry")
	case errors.Is(err, command.ErrContactAlreadyTerminal):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeContactAlreadyTerminal, "contact is already in a terminal state")
	case errors.Is(err, unverifiedcontact.ErrNotEditable):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeContactNotEditable, "only a new, an in-call or a busy contact can be edited")
	case errors.Is(err, leadform.ErrInvalid):
		writeLeadFormFault(w, err)
	case errors.Is(err, platformlead.ErrInvalid):
		// what staff typed to publish (the tier, a limit, a price, consent) is a field refusal; anything else is a form that cannot build a lead
		if !httpanswer.WriteInputRefusal(w, err) {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeInvalidLeadForm, "the lead cannot be built from this contact's form")
		}
	case errors.Is(err, unverifiedcontact.ErrInvalid), errors.Is(err, verificationcall.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, invalidCode, err.Error())
	default:
		return false
	}
	return true
}

// contactFault answers a failed console command: its mapped answer, or 500 after logging an error the console does not know.
func contactFault(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error, invalidCode string) {
	if writeContactFault(w, err, invalidCode) {
		return
	}
	log.ErrorContext(r.Context(), what+" failed", "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
}
