package ports

import (
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// paymentRoutes registers supplier payments and the payables:
//
//	POST /api/v1/purchase/payments                  record a payment, applied bill by bill (the rest is on account)
//	GET  /api/v1/purchase/payments                  list (keyset; ?supplier_id=)
//	GET  /api/v1/purchase/payments/{paymentId}      read
//	GET  /api/v1/purchase/payables                  what is owed, by due date (?bucket=not_due|1_15|16_30|31_60|over_60&supplier_id=&as_of=)
//	GET  /api/v1/purchase/payables/ageing-buckets   the company's payables by days past due
func (s server) paymentRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	p := permission.IdentityPermissions.Purchase.Payments
	read := authn.RequirePermission(verifier, validator, p.Read)
	record := authn.RequirePermission(verifier, validator, p.Record)
	mux.Handle("POST /api/v1/purchase/payments", record(http.HandlerFunc(s.recordPayment)))
	mux.Handle("GET /api/v1/purchase/payments", read(http.HandlerFunc(s.listPayments)))
	mux.Handle("GET /api/v1/purchase/payments/{paymentId}", read(http.HandlerFunc(s.getPayment)))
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
	out, err := s.a.Commands.RecordPayment.Handle(r.Context(), command.RecordPaymentCommand{TenantID: tid, Actor: actor, SupplierID: req.SupplierID,
		AmountPaise: req.AmountPaise, Method: payment.Method(req.Method), Reference: req.Reference, PaidOn: paidOn, Applications: applicationLines(req.Allocations)})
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
	v, err := s.readPayment(r, tid, id)
	if err != nil {
		s.fail(w, r, err, "get payment")
		return
	}
	writeOK(w, v)
}

func (s server) readPayment(r *http.Request, tid tenant.ID, id string) (PaymentDto, error) {
	v, err := s.a.Queries.GetPayment.Handle(r.Context(), query.GetPaymentQuery{TenantID: tid, PaymentID: payment.ID(id)})
	if err != nil {
		return PaymentDto{}, err
	}
	return paymentDto(v), nil
}

func (s server) listPayments(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	p, ok := pageQuery(w, r)
	if !ok {
		return
	}
	supplierID, ok := optionalID(w, r, "supplier_id")
	if !ok {
		return
	}
	page, err := s.a.Queries.ListPayments.Handle(r.Context(), query.ListPaymentsQuery{TenantID: tid, Supplier: supplierID, Page: p})
	if err != nil {
		s.fail(w, r, err, "list payments")
		return
	}
	writeOK(w, listOf(page, paymentRowDto))
}

func (s server) listPayables(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	p, ok := pageQuery(w, r)
	if !ok {
		return
	}
	supplierID, ok := optionalID(w, r, "supplier_id")
	if !ok {
		return
	}
	today, ok := s.today(w, r)
	if !ok {
		return
	}
	page, err := s.a.Queries.ListPayables.Handle(r.Context(), query.ListPayablesQuery{TenantID: tid, Page: p,
		Filter: query.PayablesFilter{Bucket: r.URL.Query().Get("bucket"), Supplier: supplierID, Today: today,
			Missing: strings.TrimSpace(r.URL.Query().Get("missing"))}})
	if err != nil {
		s.fail(w, r, err, "list payables")
		return
	}
	writeOK(w, listOf(page, payableRowDto))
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

// applicationLines maps the wire's allocations onto application lines: an allocation names a bill or an opening
// payable, exactly one; one naming neither or both has no target kind, which the command refuses.
func applicationLines(in []AllocationDto) []creditapplication.Line {
	out := make([]creditapplication.Line, 0, len(in))
	for _, a := range in {
		l := creditapplication.Line{TargetID: a.BillID + a.OpeningPayableID, AmountPaise: a.AmountPaise}
		switch {
		case a.BillID != "" && a.OpeningPayableID == "":
			l.TargetKind = creditapplication.TargetBill
		case a.OpeningPayableID != "" && a.BillID == "":
			l.TargetKind = creditapplication.TargetOpening
		}
		out = append(out, l)
	}
	return out
}
