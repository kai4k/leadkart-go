package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// The scope probes of the credit writes (apply credit plan 2 Task 13; F14, ADR 0075): each answers 404 for a record or
// a document outside the caller's lead scope, as for one that does not exist, and the command never runs. A write runs
// them as soon as the ids they read parse (review M4).

// requireLeadInScope is the scope probe of a write that names a customer (a receipt's, an apply's party): the lead must
// be there and in the caller's lead scope, else 404 lead_not_found; the lead is read for a whole-company caller too, so
// no write lands on a customer that does not exist (final contract review I1; precedent G4 M-1).
func requireLeadInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, lead, op string) bool {
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, op+": scope", err)
		return false
	}
	found, visible, err := query.LeadAccess(r.Context(), scope, a.Leads, tenancy.ID(tid), lead)
	if err != nil {
		internal(w, log, r, op+": lead scope", err)
		return false
	}
	if !found || !visible {
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
		return false
	}
	return true
}

// requireCreditDocumentsInScope is the scope probe of the documents a write sets against each other (review M5), after
// its customer's: a source or a target that is not there or of a customer outside the caller's lead scope answers as
// one that does not exist, 404 credit_source_not_found (c.notFound) or credit_target_not_found on its line, never
// not_same_party (which would confirm it exists).
func requireCreditDocumentsInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, q query.CreditDocumentsScopeQuery,
	c creditWrite) bool {
	scope, err := orderScope(r.Context(), a)
	if err == nil {
		q.Scope = scope
		err = a.Queries.CreditDocumentsScope.Handle(r.Context(), q)
	}
	switch {
	case err == nil:
		return true
	case errors.Is(err, creditapplication.ErrNotFound):
		mapCreditWrite(w, log, r, c, err)
	default:
		internal(w, log, r, c.op+": documents scope", err)
	}
	return false
}

// requireReceiptInScope is the scope probe of a write on a receipt: 404 receipt_not_found when it is not there or its
// customer is outside the caller's lead scope.
func requireReceiptInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id receipt.ID, op string) bool {
	err := func() error {
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			return err
		}
		return a.Queries.GetReceipt.InScope(r.Context(), query.GetReceiptQuery{TenantID: tid, ReceiptID: id, Scope: scope})
	}()
	switch {
	case err == nil:
		return true
	case errors.Is(err, query.ErrReceiptNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeReceiptNotFound, "")
	default:
		internal(w, log, r, op+": scope", err)
	}
	return false
}

// requireCreditRecordInScope runs a reversal's scope probe (probe): an application or advance refund that is not there,
// or whose customer is outside the caller's lead scope, is its 404; the command never runs.
func requireCreditRecordInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, probe func(context.Context) error) bool {
	err := probe(r.Context())
	switch {
	case err == nil:
		return true
	case errors.Is(err, creditapplication.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeCreditApplicationNotFound, "")
	case errors.Is(err, advancerefund.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeAdvanceRefundNotFound, "")
	default:
		internal(w, log, r, op+": scope", err)
	}
	return false
}
