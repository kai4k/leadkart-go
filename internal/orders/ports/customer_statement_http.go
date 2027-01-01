package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// handleGetCustomerStatement is GET /orders/customers/{customerLeadId}/statements?from=&to= (PBI-15). Both dates are
// optional: to defaults to today, from to the start of its financial year. 422 validation_failed for a bad date,
// errors.from=after_to or errors.to=range_too_long; 422 statement_too_long for a range with too many entries; 404
// lead_not_found for a customer not there or outside the caller's lead scope (ADR 0075).
func handleGetCustomerStatement(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		lead, ok := httpanswer.PathID(w, r, "customerLeadId")
		if !ok {
			return
		}
		from, ok := statementDate(w, r, "from")
		if !ok {
			return
		}
		to, ok := statementDate(w, r, "to")
		if !ok {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "get customer statement: scope", err)
			return
		}
		v, err := a.Queries.GetCustomerStatement.Handle(r.Context(),
			query.GetCustomerStatementQuery{TenantID: tid, CustomerLeadID: lead, Scope: scope, From: from, To: to})
		switch {
		case errors.Is(err, query.ErrCustomerNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
		case errors.Is(err, query.ErrStatementFromAfterTo):
			statementFieldError(w, "from", "after_to")
		case errors.Is(err, query.ErrStatementRangeTooLong):
			statementFieldError(w, "to", "range_too_long")
		case errors.Is(err, query.ErrStatementTooLong):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeStatementTooLong, "the range has too many entries; choose a shorter one")
		case errors.Is(err, query.ErrStatementTooManyBills):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeStatementTooLong, "the customer has too many unpaid bills to list on one statement")
		case err != nil:
			internal(w, log, r, "get customer statement", err)
		default:
			httpanswer.WriteJSON(w, http.StatusOK, statementDto(v))
		}
	})
}

// statementDate reads an optional YYYY-MM-DD query parameter; the zero time when absent.
func statementDate(w http.ResponseWriter, r *http.Request, name string) (time.Time, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return time.Time{}, true
	}
	d, err := time.Parse(dateLayout, raw)
	if err != nil {
		statementFieldError(w, name, "invalid_format")
		return time.Time{}, false
	}
	return d, true
}

func statementFieldError(w http.ResponseWriter, field, reason string) {
	httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{field: {reason}})
}

func statementDto(v query.CustomerStatement) CustomerStatementDto {
	out := CustomerStatementDto{
		CustomerLeadID: v.CustomerLeadID, CustomerName: v.CustomerName, CustomerPhoneE164: v.CustomerPhoneE164,
		From: v.From.Format(dateLayout), To: v.To.Format(dateLayout), AsOf: v.AsOf,
		OpeningBalancePaise: v.OpeningBalancePaise, TotalDebitPaise: v.TotalDebitPaise,
		TotalCreditPaise: v.TotalCreditPaise, ClosingBalancePaise: v.ClosingBalancePaise,
		Entries: make([]StatementEntryDto, 0, len(v.Entries)), OpenBills: make([]StatementBillDto, 0, len(v.OpenBills)),
	}
	for _, e := range v.Entries {
		out.Entries = append(out.Entries, StatementEntryDto{
			Date: e.Date.Format(dateLayout), Kind: e.Kind, DocumentKind: e.DocumentKind, DocumentID: e.DocumentID,
			Number: e.Number, Narration: e.Narration, DebitPaise: e.DebitPaise, CreditPaise: e.CreditPaise,
			AppliedPaise: e.AppliedPaise, BalancePaise: e.BalancePaise,
		})
	}
	for _, b := range v.OpenBills {
		out.OpenBills = append(out.OpenBills, StatementBillDto{
			DocumentKind: b.DocumentKind, DocumentID: b.DocumentID, Number: b.Number, Date: b.Date.Format(dateLayout),
			DueOn: b.DueOn.Format(dateLayout), AmountPaise: b.AmountPaise, OutstandingPaise: b.OutstandingPaise, DaysOverdue: b.DaysOverdue,
		})
	}
	return out
}
