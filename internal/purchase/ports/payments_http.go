package ports

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// paymentRoutes registers supplier payments and the payables:
//
//	POST /api/v1/purchase/payments                  record a payment, applied bill by bill (the rest is on account)
//	GET  /api/v1/purchase/payments                  list (ADR 0089: ?sort=&status=&method=&paid_from=&paid_to=&q=&supplier_id=)
//	GET  /api/v1/purchase/payments/{paymentId}      read
//	POST /api/v1/purchase/payments/{paymentId}/cancellations   cancel a payment entered by mistake (its live applications reversed)
//	GET  /api/v1/purchase/payables                  what is owed, by due date (?bucket=not_due|1_15|16_30|31_60|over_60&supplier_id=&as_of=)
//	GET  /api/v1/purchase/payables/ageing-buckets   the company's payables by days past due
func (s server) paymentRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	p := permission.IdentityPermissions.Purchase.Payments
	read := authn.RequirePermission(verifier, validator, p.Read)
	record := authn.RequirePermission(verifier, validator, p.Record)
	mux.Handle("POST /api/v1/purchase/payments", record(http.HandlerFunc(s.recordPayment)))
	mux.Handle("GET /api/v1/purchase/payments", read(http.HandlerFunc(s.listPayments)))
	mux.Handle("GET /api/v1/purchase/payments/{paymentId}", read(http.HandlerFunc(s.getPayment)))
	mux.Handle("POST /api/v1/purchase/payments/{paymentId}/cancellations", record(http.HandlerFunc(s.cancelPayment)))
	mux.Handle("GET /api/v1/purchase/payables", read(http.HandlerFunc(s.listPayables)))
	mux.Handle("GET /api/v1/purchase/payables/ageing-buckets", read(http.HandlerFunc(s.payablesAgeing)))
}

func (s server) recordPayment(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	var req PaymentRequest
	if !decode(w, r, &req) {
		return
	}
	paidOn, ok := dateField(w, "paid_on", req.PaidOn)
	if !ok || !s.notAfterToday(w, "paid_on", paidOn) {
		return
	}
	author, ok := creditAuthor(w, r)
	if !ok {
		return
	}
	supplierID, ok := bodyID(w, "supplier_id", req.SupplierID)
	if !ok {
		return
	}
	lines, ok := applicationLines(w, req.Applications)
	if !ok {
		return
	}
	out, err := s.a.Commands.RecordPayment.Handle(r.Context(), command.RecordPaymentCommand{TenantID: tid, Actor: actor, Author: author,
		SupplierID: supplierID, AmountPaise: req.AmountPaise, Method: payment.Method(req.Method), Reference: req.Reference, PaidOn: paidOn,
		Applications: lines})
	if err != nil {
		s.fail(w, r, err, "record payment")
		return
	}
	created(w, out.PaymentID.String(), out.Number, out.Warnings)
}

func (s server) getPayment(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "paymentId")
	if !ok {
		return
	}
	v, err := s.readPayment(r.Context(), tid, id)
	if err != nil {
		s.fail(w, r, err, "get payment")
		return
	}
	writeOK(w, v)
}

// cancelPayment cancels a payment entered by mistake: its live applications are reversed with the reason, and it keeps
// its number. It answers the payment as its GET to a holder of purchase.payments.read, else 204 (ADR 0074).
func (s server) cancelPayment(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	author, ok := creditAuthor(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "paymentId")
	if !ok {
		return
	}
	var req ReasonRequest
	if !decode(w, r, &req) {
		return
	}
	err := s.a.Commands.CancelPayment.Handle(r.Context(), command.CancelPaymentCommand{TenantID: tid, Author: author, PaymentID: payment.ID(id),
		Reason: req.Reason, Today: company.BusinessDay(s.a.Now())})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Payments.Read, "cancel payment", err, func(ctx context.Context) (PaymentDto, error) {
		return s.readPayment(ctx, tid, id)
	})
}

func (s server) readPayment(ctx context.Context, tid tenancy.ID, id string) (PaymentDto, error) {
	v, err := s.a.Queries.GetPayment.Handle(ctx, query.GetPaymentQuery{TenantID: tid, PaymentID: payment.ID(id)})
	if err != nil {
		return PaymentDto{}, err
	}
	return paymentDto(v), nil
}

func (s server) listPayables(w http.ResponseWriter, r *http.Request) {
	q, ok := s.payablesRequest(w, r)
	if !ok {
		return
	}
	page, err := s.a.Queries.ListPayables.Handle(r.Context(), q)
	if err != nil {
		s.fail(w, r, err, "list payables")
		return
	}
	writeOK(w, listOf(page, payableRowDto))
}

// payablesRequest is the payables list's parser, which its export shares.
func (s server) payablesRequest(w http.ResponseWriter, r *http.Request) (query.ListPayablesQuery, bool) {
	var none query.ListPayablesQuery
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return none, false
	}
	supplierID, ok := optionalID(w, r, "supplier_id")
	if !ok {
		return none, false
	}
	today, ok := s.today(w, r)
	if !ok {
		return none, false
	}
	filter := query.PayablesFilter{Bucket: r.URL.Query().Get("bucket"), Supplier: supplierID, Today: today,
		Missing: strings.TrimSpace(r.URL.Query().Get("missing"))}
	p, ok := pageQuery(w, r, filter.Filtered(pagination.BindTenant(pagination.ListPurchasePayables, tid)))
	if !ok {
		return none, false
	}
	return query.ListPayablesQuery{TenantID: tid, Page: p, Filter: filter}, true
}

func (s server) payablesAgeing(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	today, ok := s.today(w, r)
	if !ok {
		return
	}
	a, err := s.a.Queries.PayablesAgeing.Handle(r.Context(), query.PayablesAgeingQuery{TenantID: tid, Today: today})
	if err != nil {
		s.fail(w, r, err, "payables ageing")
		return
	}
	writeOK(w, ageingDto(a))
}

// applicationLines maps the wire's application lines onto the command's, each target id canonical ([bodyID], keyed
// applications[i].target_id); a target_kind outside bill | opening is refused by the command (invalid_credit_application).
func applicationLines(w http.ResponseWriter, in []ApplicationLineDto) ([]creditapplication.Line, bool) {
	out := make([]creditapplication.Line, 0, len(in))
	for i, a := range in {
		id, ok := bodyID(w, fmt.Sprintf("applications[%d].target_id", i), a.TargetID)
		if !ok {
			return nil, false
		}
		out = append(out, creditapplication.Line{TargetKind: creditapplication.TargetKind(a.TargetKind), TargetID: id, AmountPaise: a.AmountPaise})
	}
	return out, true
}
