package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
)

// ParseInvoiceListFilter reads the invoices list's filters and sort (design 1.12). A refusal is a
// [*listquery.Error] naming the parameter. It does not read the cursor or the page size, so an export
// of the same set reads the same parameters.
func ParseInvoiceListFilter(q url.Values) (query.InvoiceListFilter, error) {
	var f query.InvoiceListFilter
	refuse := func(code, detail string) (query.InvoiceListFilter, error) {
		return query.InvoiceListFilter{}, &listquery.Error{Code: code, Detail: detail}
	}
	opt, err := invoicesSpec.ParseSortQuery(q)
	if err != nil {
		return f, err
	}
	f.Sort = opt.Sort
	f.Status = query.InvoiceStatus(strings.TrimSpace(q.Get("status")))
	if f.Status != "" && !f.Status.IsValid() {
		return refuse(listquery.CodeInvalidFilter, "status: open, overdue, paid or cancelled")
	}
	issued, err := invoicesSpec.ParseDateRange(q, "issued")
	if err != nil {
		return f, err
	}
	f.IssuedFrom, f.IssuedTo = issued.From, issued.To
	if raw := strings.TrimSpace(q.Get("customer_lead_id")); raw != "" {
		var ok bool
		if f.CustomerLeadID, ok = authn.CanonicalID(raw); !ok {
			return refuse(errCodeInvalidCustomerLead, "customer_lead_id must be a UUID")
		}
	}
	f.CustomerText = strings.TrimSpace(q.Get("customer"))
	switch n := utf8.RuneCountInString(f.CustomerText); {
	case n == 0:
	case n < minCustomerQueryChars:
		return refuse(errCodeCustomerQueryTooShort, "customer must be at least 3 characters")
	case n > maxCustomerQueryChars:
		return refuse(errCodeCustomerQueryTooLong, "customer must be at most 100 characters")
	}
	number, err := invoicesSpec.PrefixQuery(q, "number", 1, maxInvoiceNumberChars)
	if err != nil {
		return f, err
	}
	if number != "" && f.CustomerText != "" {
		return refuse(listquery.CodeInvalidFilter, "number and customer cannot be searched together")
	}
	if seq, err := strconv.ParseInt(number, 10, 64); err == nil && seq > 0 {
		f.NumberSeq = seq
	} else {
		f.Number = strings.ToUpper(number)
	}
	return f, nil
}

func handleListInvoices(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := invoicesListRequest(w, r, log, a)
		if !ok {
			return
		}
		page, err := a.Queries.ListInvoices.Handle(r.Context(), p)
		if errors.Is(err, query.ErrCustomerSearchTooBroad) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooBroad, "that name matches too many customers: type more of it")
			return
		}
		if err != nil {
			internal(w, log, r, "list invoices", err)
			return
		}
		out := ListInvoicesResponse{Items: make([]InvoiceRowDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: p.Filter.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, invoiceRowToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// invoicesListRequest is the query the list runs for r, with the caller's scope; the export replays it.
func invoicesListRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (query.ListInvoicesPageQuery, bool) {
	var none query.ListInvoicesPageQuery
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return none, false
	}
	p, ok := parseInvoiceListPage(w, r, log, tid)
	if !ok {
		return none, false
	}
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, "list invoices: resolve scope", err)
		return none, false
	}
	p.Scope = scope
	return p, true
}

// parseInvoiceListPage is the filter plus the list's cursor and page size.
func parseInvoiceListPage(w http.ResponseWriter, r *http.Request, log *slog.Logger, tid tenancy.ID) (query.ListInvoicesPageQuery, bool) {
	q := r.URL.Query()
	p := query.ListInvoicesPageQuery{TenantID: tid}
	refused := func(err error) bool {
		if err == nil {
			return false
		}
		if !httpanswer.ListQueryProblem(w, err) {
			internal(w, log, r, "parse list query", err)
		}
		return true
	}
	var err error
	p.Filter, err = ParseInvoiceListFilter(q)
	if refused(err) {
		return p, false
	}
	p.Cursor, err = pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(invoicesSpec.Key, tid), p.Filter.Sort.String(), pagination.ValueTime)
	if refused(err) {
		return p, false
	}
	var ok bool
	p.PageSize, ok = httpanswer.PageSize(w, q.Get("page_size"))
	return p, ok
}

func invoiceRowToDto(v query.InvoiceRowView) InvoiceRowDto {
	return InvoiceRowDto{
		ID: v.ID, NumberDisplay: v.Number, IssuedAt: v.IssuedAt, OrderID: v.OrderID, CustomerLeadID: v.CustomerLeadID,
		CustomerName: v.CustomerName, BuyerGSTIN: v.BuyerGSTIN, PlaceOfSupply: v.PlaceOfSupply, TaxablePaise: v.TaxablePaise,
		CGSTPaise: v.CGSTPaise, SGSTPaise: v.SGSTPaise, IGSTPaise: v.IGSTPaise, RoundOffPaise: v.RoundOffPaise,
		GrandTotalPaise: v.GrandTotalPaise, OutstandingPaise: v.OutstandingPaise, DueOn: v.DueOn.Format(time.DateOnly),
		Status: string(v.Status),
	}
}

func handleGetInvoiceByID(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseInvoiceID(w, r)
		if !ok {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "get invoice: scope", err)
			return
		}
		v, err := a.Queries.GetInvoice.Handle(r.Context(), query.GetInvoiceQuery{TenantID: tid, InvoiceID: invoice.ID(id), Scope: scope})
		switch {
		case errors.Is(err, query.ErrInvoiceNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeInvoiceNotFound, "")
		case err != nil:
			internal(w, log, r, "get invoice", err)
		default:
			httpanswer.WriteJSON(w, http.StatusOK, invoiceToDto(*v))
		}
	})
}

func handleGetCreditNoteByID(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, v, ok := visibleCreditNote(w, log, r, a, "get credit note")
		if ok {
			httpanswer.WriteJSON(w, http.StatusOK, creditNoteDetailToDto(v))
		}
	})
}

// handleRetryRestock is POST /orders/credit-notes/{creditNoteId}/restocks/retry: a note whose goods Inventory has not
// answered asks again; 200 the note as its GET. The scope is the GET's.
func handleRetryRestock(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, _, ok := visibleCreditNote(w, log, r, a, "retry restock")
		if !ok {
			return
		}
		err := a.Commands.ResendRestock.Handle(r.Context(), command.ResendRestockCommand{TenantID: tid, CreditNoteID: id})
		switch {
		case errors.Is(err, command.ErrNothingPending):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeNotPending, "the note is not waiting for its goods to be received")
			return
		case err != nil:
			internal(w, log, r, "retry restock", err)
			return
		}
		if _, _, v, ok := visibleCreditNote(w, log, r, a, "retry restock"); ok {
			httpanswer.WriteJSON(w, http.StatusOK, creditNoteDetailToDto(v))
		}
	})
}

func creditNoteDetailToDto(v *query.CreditNoteDetailView) CreditNoteDetailDto {
	return CreditNoteDetailDto{CreditNoteDto: creditNoteToDto(v.CreditNoteView), Against: CreditNoteAgainstDto(v.Against)}
}

// visibleCreditNote reads the note of the path inside the caller's lead scope; ok false means the answer is written.
func visibleCreditNote(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, op string) (tenancy.ID, creditnote.ID, *query.CreditNoteDetailView, bool) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return "", "", nil, false
	}
	id, ok := authn.CanonicalID(r.PathValue("creditNoteId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCreditNoteID, "creditNoteId must be a UUID")
		return "", "", nil, false
	}
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, op+": scope", err)
		return "", "", nil, false
	}
	v, err := a.Queries.GetCreditNote.Handle(r.Context(), query.GetCreditNoteQuery{TenantID: tid, CreditNoteID: creditnote.ID(id), Scope: scope})
	switch {
	case errors.Is(err, query.ErrCreditNoteNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeCreditNoteNotFound, "")
	case err != nil:
		internal(w, log, r, op, err)
	default:
		return tid, creditnote.ID(id), v, true
	}
	return "", "", nil, false
}
