package ports

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// The credit applications (apply credit plan 2 Task 13): a customer's credit (a receipt's money on account, an opening
// credit, an overpaid invoice) set against the customer's invoices and opening bills, and the reversal of one. Both
// need orders.payments.record and answer the source as its GET (ADR 0074): a receipt, an opening receivable or the
// invoice's receivable, to a holder of orders.payments.read who sees it, else 204.

// handleApplyCredit is POST /orders/credit-applications {party_id, source_kind, source_id, applied_on?, applications}.
// The scope probes run as soon as the ids they read parse (party_id, source_id, each target_id; 422 invalid_id when one
// is no UUID): the party (404 lead_not_found), then the source and the targets (404 credit_source_not_found, or
// credit_target_not_found on the line, for one not there or of a customer outside the caller's lead scope); the date
// and the rest after them.
func handleApplyCredit(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		by, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		var req ApplyCreditRequest
		if !decode(w, r, &req) {
			return
		}
		party, ok := bodyID(w, "party_id", req.PartyID)
		if !ok {
			return
		}
		sourceID, ok := bodyID(w, "source_id", req.SourceID)
		if !ok {
			return
		}
		lines, ok := applicationLines(w, req.Applications)
		if !ok {
			return
		}
		if !requireLeadInScope(w, log, r, a, tid, party, "apply credit") {
			return
		}
		c := creditWrite{op: "apply credit", notFound: errCodeCreditSourceNotFound, date: "applied_on"}
		kind := creditapplication.SourceKind(req.SourceKind)
		if !requireCreditDocumentsInScope(w, log, r, a, query.CreditDocumentsScopeQuery{TenantID: tid, SourceKind: kind, SourceID: sourceID,
			Lines: lines}, c) {
			return
		}
		appliedOn, ok := parseDate(w, "applied_on", req.AppliedOn)
		if !ok {
			return
		}
		src, err := a.Commands.ApplyCredit.Handle(r.Context(), command.ApplyCreditCommand{
			TenantID: tid, Author: creditapplication.Author{MembershipID: by, OperatorPersonID: operator}, PartyID: party,
			SourceKind: kind, SourceID: sourceID, AppliedOn: appliedOn, Lines: lines,
		})
		answerSource(w, log, r, a, tid, c, src, err)
	})
}

// handleReverseCreditApplication is POST /orders/credit-applications/{applicationId}/reversals {reason}: the
// application's party is the scope probe (404 credit_application_not_found).
func handleReverseCreditApplication(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		by, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		raw, ok := authn.CanonicalID(r.PathValue("applicationId"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidApplicationID, "applicationId must be a UUID")
			return
		}
		id := creditapplication.ID(raw)
		var req ReasonRequest
		if !decode(w, r, &req) {
			return
		}
		if !requireCreditRecordInScope(w, log, r, "reverse credit application", func(ctx context.Context) error {
			scope, err := orderScope(ctx, a)
			if err != nil {
				return err
			}
			return a.Queries.CreditRecordScope.Handle(ctx, query.CreditRecordScopeQuery{TenantID: tid, ApplicationID: id, Scope: scope})
		}) {
			return
		}
		src, err := a.Commands.ReverseCreditApplication.Handle(r.Context(), command.ReverseCreditApplicationCommand{
			TenantID: tid, Author: creditapplication.Author{MembershipID: by, OperatorPersonID: operator}, ApplicationID: id, Reason: req.Reason,
		})
		answerSource(w, log, r, a, tid, creditWrite{op: "reverse credit application", notFound: errCodeCreditApplicationNotFound}, src, err)
	})
}

// answerSource answers a write on a source's credit (ADR 0074): the source as its own GET (a receipt, an opening
// receivable, an invoice's receivable) to a holder of orders.payments.read who sees it, else 204.
func answerSource(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, c creditWrite, src command.SourceRef,
	err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[any]{
		Log: log, What: "orders: read the source after " + c.op, Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { mapCreditWrite(w, log, r, c, err) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Payments.Read)
		},
		Read: func(ctx context.Context) (any, error) { return readSource(ctx, a, tid, src) },
		Hidden: func(err error) bool {
			return errors.Is(err, query.ErrReceiptNotFound) || errors.Is(err, openingreceivable.ErrNotFound) || errors.Is(err, receivable.ErrNotFound)
		},
		WriteJSON: httpanswer.WriteJSON,
	})
}

// readSource is the GET of a source, the same conversion its own GET route answers, so the bytes are equal.
func readSource(ctx context.Context, a app.Application, tid tenant.ID, src command.SourceRef) (any, error) {
	switch src.Kind {
	case creditapplication.SourceReceipt:
		return readReceiptDto(ctx, a, tid, receipt.ID(src.ID))
	case creditapplication.SourceOpening:
		scope, err := orderScope(ctx, a)
		if err != nil {
			return nil, err
		}
		v, err := a.Queries.GetOpeningReceivable.Handle(ctx, query.GetOpeningReceivableQuery{TenantID: tid, ID: openingreceivable.ID(src.ID), Scope: scope})
		if err != nil {
			return nil, err
		}
		return openingReceivableToDto(v), nil
	case creditapplication.SourceInvoice:
		return readReceivableDetail(ctx, a, tid, src.ID)
	}
	// a write answers only after the command accepted the kind; an unknown one was refused before any read
	return nil, fmt.Errorf("orders: read the source: kind %q", src.Kind)
}

// handleListCreditApplications is GET /orders/credit-applications?party_id=|source_id=|target_id=&cursor=&page_size=
// (apply credit plan 2 T14): one customer's, one source's or one target's applications and reversals, newest first.
// Exactly one filter (400 invalid_filter); a filter that is no UUID is 400 invalid_id ([httpanswer.QueryID]: the
// purchase list answers alike). The filter's customer is probed for the caller's lead scope first: 404
// lead_not_found, credit_source_not_found or credit_target_not_found for one not there or outside it (ADR 0075).
func handleListCreditApplications(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		cursor, err := pagination.Decode(q.Get("cursor"))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, "invalid cursor")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		var f query.CreditApplicationFilter
		for _, p := range []struct {
			name string
			into *string
		}{{"party_id", &f.PartyID}, {"source_id", &f.SourceID}, {"target_id", &f.TargetID}} {
			if *p.into, ok = httpanswer.QueryID(w, p.name, q.Get(p.name)); !ok {
				return
			}
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "list credit applications: scope", err)
			return
		}
		page, err := a.Queries.ListCreditApplications.Handle(r.Context(), query.ListCreditApplicationsQuery{TenantID: tid, Filter: f, Cursor: cursor,
			PageSize: size, Scope: scope})
		switch {
		case errors.Is(err, query.ErrInvalidFilter):
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidFilter, "give exactly one of party_id, source_id, target_id")
			return
		case errors.Is(err, query.ErrCustomerNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
			return
		case errors.Is(err, query.ErrCreditSourceNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeCreditSourceNotFound, "")
			return
		case errors.Is(err, query.ErrCreditTargetNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeCreditTargetNotFound, "")
			return
		case err != nil:
			internal(w, log, r, "list credit applications", err)
			return
		}
		out := ListCreditApplicationsResponse{Items: make([]CreditApplicationDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, creditApplicationDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func creditApplicationDto(v query.CreditApplicationRow) CreditApplicationDto {
	return CreditApplicationDto{ID: v.ID, PartyID: v.PartyID, SourceKind: string(v.SourceKind), SourceID: v.SourceID, SourceNumber: v.SourceNumber,
		TargetKind: string(v.TargetKind), TargetID: v.TargetID, TargetNumber: v.TargetNumber, AmountPaise: v.AmountPaise,
		AppliedOn: v.AppliedOn.Format(dateLayout), ReversesID: v.ReversesID, ReversedByID: v.ReversedByID, Reason: v.Reason, CreatedAt: v.CreatedAt,
		CreatedByMembershipID: v.Author.MembershipID.String(), CreatedBySupport: v.Author.OperatorPersonID != ""}
}
