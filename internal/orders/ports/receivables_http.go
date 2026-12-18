package ports

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

const (
	errCodeInvalidInvoiceID     = "invalid_invoice_id"
	errCodeReceivableNotFound   = "receivable_not_found"
	errCodeInvalidDueFilter     = "invalid_due_status_filter"
	errCodeInvalidBucketFilter  = "invalid_bucket_filter"
	errCodeInvalidDueOn         = "invalid_due_on"
	errCodeReceivableValidation = "receivable_invalid"
	// errCodeInvalidMissingFilter is a ?missing= value that names no gap (the code every module answers).
	errCodeInvalidMissingFilter = "invalid_missing_filter"
)

func parseInvoiceID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id, ok := authn.CanonicalID(r.PathValue("invoiceId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidInvoiceID, "invoiceId must be a UUID")
		return "", false
	}
	return id, true
}

func receivableToDto(v query.ReceivableView) ReceivableDto {
	return ReceivableDto{
		DocumentKind: v.DocumentKind, DocumentID: v.DocumentID, InvoiceID: nonEmpty(v.InvoiceID), OrderID: nonEmpty(v.OrderID),
		OpeningReceivableID: nonEmpty(v.OpeningReceivableID), CustomerLeadID: v.CustomerLeadID,
		CustomerName: v.CustomerName, CustomerPhoneE164: v.CustomerPhoneE164, InvoiceNumber: v.InvoiceNumber,
		IssuedAt: v.IssuedAt, DueOn: v.DueOn.Format(dateLayout), Status: string(v.Status),
		DaysPastDue: v.DaysPastDue, Bucket: string(v.Bucket),
		BilledPaise: v.BilledPaise, ReceivedPaise: v.ReceivedPaise, CreditedPaise: v.CreditedPaise,
		WrittenOffPaise: v.WrittenOffPaise, ChargesPaise: v.ChargesPaise, OutstandingPaise: v.OutstandingPaise, InChequesPaise: v.InChequesPaise,
		AppliedInPaise: v.AppliedInPaise, AppliedOutPaise: v.AppliedOutPaise, CustomerCreditToApplyPaise: v.CustomerCreditToApplyPaise, Settling: v.Settling,
		LastRemindedAt: v.LastRemindedAt,
	}
}

// nonEmpty is nil for "" (a JSON null) and &s otherwise.
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func handleListReceivables(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		p, ok := parseListParams(w, r, pagination.BindTenant(pagination.ListOrdersReceivables, tid), func(s string) bool { return receivable.Status(s).IsValid() })
		if !ok {
			return
		}
		bucket := receivable.Bucket(strings.TrimSpace(r.URL.Query().Get("bucket")))
		if bucket != "" && !bucket.IsValid() {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBucketFilter, "bucket is not a known ageing bucket")
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "list receivables: resolve scope", err)
			return
		}
		page, err := a.Queries.ListReceivables.Handle(r.Context(), query.ListReceivablesPageQuery{
			TenantID: tid, Cursor: p.cursor, PageSize: p.pageSize, Scope: scope,
			Status: receivable.Status(p.state), Bucket: bucket, CustomerLeadID: p.customerLeadID, Customer: p.customer,
			Missing: strings.TrimSpace(r.URL.Query().Get("missing")),
		})
		if errors.Is(err, query.ErrInvalidMissingFilter) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMissingFilter, "missing must be bill_number")
			return
		}
		if errors.Is(err, query.ErrCustomerSearchTooBroad) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooBroad, "that name matches too many customers: type more of it")
			return
		}
		if err != nil {
			internal(w, log, r, "list receivables", err)
			return
		}
		out := ListReceivablesResponse{Items: make([]ReceivableDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, receivableToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func readReceivableDetail(ctx context.Context, a app.Application, tid tenant.ID, invoiceID string) (ReceivableDetailDto, error) {
	scope, err := orderScope(ctx, a)
	if err != nil {
		return ReceivableDetailDto{}, err
	}
	d, err := a.Queries.GetReceivable.Handle(ctx, query.GetReceivableQuery{TenantID: tid, InvoiceID: invoiceID, Scope: scope})
	if err != nil {
		return ReceivableDetailDto{}, err
	}
	out := ReceivableDetailDto{ReceivableDto: receivableToDto(d.Receivable), Reminders: make([]PaymentReminderDto, 0, len(d.Reminders))}
	for _, m := range d.Reminders {
		out.Reminders = append(out.Reminders, PaymentReminderDto{ID: m.ID, Channel: m.Channel, Note: m.Note, RemindedBy: m.RemindedBy, RemindedAt: m.RemindedAt})
	}
	return out, nil
}

func handleGetReceivable(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseInvoiceID(w, r)
		if !ok {
			return
		}
		d, err := readReceivableDetail(r.Context(), a, tid, id)
		if errors.Is(err, receivable.ErrNotFound) {
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeReceivableNotFound, "")
			return
		}
		if err != nil {
			internal(w, log, r, "get receivable", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, d)
	})
}

// requireReceivableInScope is the first step of a write on a receivable: the invoice's customer
// must be in the caller's lead scope, else 404 receivable_not_found and the command never runs.
// It is a light probe (the row and the scope), not the whole GET (RCV-M5).
func requireReceivableInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id, op string) bool {
	err := func() error {
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			return err
		}
		return a.Queries.GetReceivable.InScope(r.Context(), query.GetReceivableQuery{TenantID: tid, InvoiceID: id, Scope: scope})
	}()
	switch {
	case err == nil:
		return true
	case errors.Is(err, receivable.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeReceivableNotFound, "")
	default:
		internal(w, log, r, op+": scope", err)
	}
	return false
}

func mapReceivableWrite(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	switch {
	case errors.Is(err, receivable.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeReceivableNotFound, "")
	case errors.Is(err, receivable.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeReceivableValidation, err.Error())
	default:
		internal(w, log, r, op, err)
	}
}

func handleChangeDueDate(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseInvoiceID(w, r)
		if !ok {
			return
		}
		var req ChangeDueDateRequest
		if !decode(w, r, &req) {
			return
		}
		due, perr := time.Parse(dateLayout, strings.TrimSpace(req.DueOn))
		if perr != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidDueOn, "due_on must be a date, YYYY-MM-DD")
			return
		}
		if !requireReceivableInScope(w, log, r, a, tid, id, "change due date") {
			return
		}
		err := a.Commands.ChangeDueDate.Handle(r.Context(), command.ChangeDueDateCommand{
			TenantID: tid, InvoiceID: id, DueOn: due, Reason: req.Reason, By: actor,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[ReceivableDto]{
			Log: log, What: "orders: read receivable after due-date change", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) { mapReceivableWrite(w, log, r, "change due date", err) },
			MayRead: func(ctx context.Context) bool {
				return authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Payments.Read)
			},
			Read: func(ctx context.Context) (ReceivableDto, error) {
				d, err := readReceivableDetail(ctx, a, tid, id)
				return d.ReceivableDto, err
			},
			Hidden:    func(err error) bool { return errors.Is(err, receivable.ErrNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func handleLogReminder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseInvoiceID(w, r)
		if !ok {
			return
		}
		var req LogReminderRequest
		if !decode(w, r, &req) {
			return
		}
		if !requireReceivableInScope(w, log, r, a, tid, id, "log reminder") {
			return
		}
		rid, err := a.Commands.LogReminder.Handle(r.Context(), command.LogReminderCommand{
			TenantID: tid, InvoiceID: id, Channel: receivable.Channel(req.Channel), Note: req.Note, By: actor,
		})
		if err != nil {
			mapReceivableWrite(w, log, r, "log reminder", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedIDResponse{ID: rid})
	})
}
