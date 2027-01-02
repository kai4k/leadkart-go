package ports

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// billRoutes registers the supplier bills:
//
//	POST /api/v1/purchase/bills                              enter a bill against received lines
//	POST /api/v1/purchase/bill-previews                      total an unsaved bill; changes nothing
//	GET  /api/v1/purchase/bills                              list (keyset; ?supplier_id=)
//	GET  /api/v1/purchase/bills/{billId}                     read
//	POST /api/v1/purchase/bills/{billId}/variance-acceptances  release a bill held for a rate variance
//	POST /api/v1/purchase/bills/{billId}/cancellations          cancel a bill nothing has settled; its receipts are released by event
//
// Releasing a held bill is the checker's step: it needs purchase.bills.accept_variance (seeded to
// managers only), and the person who entered the bill can never release it (403 own_bill).
func (s server) billRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	p := permission.IdentityPermissions.Purchase.Bills
	read := authn.RequirePermission(verifier, validator, p.Read)
	manage := authn.RequirePermission(verifier, validator, p.Manage)
	release := authn.RequirePermission(verifier, validator, p.AcceptVariance)
	mux.Handle("POST /api/v1/purchase/bills", manage(http.HandlerFunc(s.postBill)))
	mux.Handle("POST /api/v1/purchase/bill-previews", manage(http.HandlerFunc(s.postBillPreview)))
	mux.Handle("GET /api/v1/purchase/bills", read(http.HandlerFunc(s.listBills)))
	mux.Handle("GET /api/v1/purchase/bills/{billId}", read(http.HandlerFunc(s.getBill)))
	mux.Handle("PUT /api/v1/purchase/bills/{billId}", manage(http.HandlerFunc(s.reviseBill)))
	mux.Handle("POST /api/v1/purchase/bills/{billId}/variance-acceptances", release(http.HandlerFunc(s.acceptVariance)))
	mux.Handle("POST /api/v1/purchase/bills/{billId}/cancellations", manage(http.HandlerFunc(s.cancelBill)))
}

func (s server) readBill(ctx context.Context, tid tenancy.ID, id string) (BillDto, error) {
	v, err := s.a.Queries.GetBill.Handle(ctx, query.GetBillQuery{TenantID: tid, BillID: bill.ID(id)})
	if err != nil {
		return BillDto{}, err
	}
	return billDto(v), nil
}

func (s server) postBill(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	var req BillRequest
	if !decode(w, r, &req) {
		return
	}
	supplierID, ok := bodyID(w, "supplier_id", req.SupplierID)
	if !ok {
		return
	}
	cmd, ok := s.billCommand(w, req)
	if !ok {
		return
	}
	cmd.TenantID, cmd.Actor, cmd.SupplierID = tid, actor, supplierID
	out, err := s.a.Commands.PostBill.Handle(r.Context(), cmd)
	if err != nil {
		s.fail(w, r, err, "post bill")
		return
	}
	created(w, out.BillID.String(), out.Number, nil)
}

// billVersion is the version the caller read: without it an approval or an edit could land on a bill they never saw.
func billVersion(w http.ResponseWriter, req BillVersionRequest) (int64, bool) {
	if req.Version == nil {
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidationFailed, map[string][]string{"version": {bulkimport.CodeRequired}})
		return 0, false
	}
	return *req.Version, true
}

// reviseBill takes the body of postBill and the version edited; supplier_id is not read, a bill never changes supplier.
func (s server) reviseBill(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "billId")
	if !ok {
		return
	}
	var req ReviseBillRequest
	if !decode(w, r, &req) {
		return
	}
	version, ok := billVersion(w, req.BillVersionRequest)
	if !ok {
		return
	}
	cmd, ok := s.billCommand(w, req.BillRequest)
	if !ok {
		return
	}
	cmd.TenantID, cmd.Actor = tid, actor
	_, err := s.a.Commands.ReviseBill.Handle(r.Context(), command.ReviseBillCommand{PostBillCommand: cmd, BillID: bill.ID(id), Version: version})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Bills.Read, "revise bill", err, func(ctx context.Context) (BillDto, error) {
		return s.readBill(ctx, tid, id)
	})
}

// billCommand reads what the member typed of a bill.
func (s server) billCommand(w http.ResponseWriter, req BillRequest) (command.PostBillCommand, bool) {
	var none command.PostBillCommand
	billDate, ok := dateField(w, "bill_date", req.BillDate)
	if !ok || !s.notAfterToday(w, "bill_date", billDate) {
		return none, false
	}
	if req.InvoiceTotalPaise == nil {
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, "invalid_bill", map[string][]string{"invoice_total_paise": {"required"}})
		return none, false
	}
	lines, ok := billLines(w, req.Lines, false)
	if !ok {
		return none, false
	}
	return command.PostBillCommand{InvoiceNo: req.InvoiceNo, BillDate: billDate, ITCEligible: itcEligible(req),
		InvoiceTotalPaise: *req.InvoiceTotalPaise, Lines: lines, Charges: billCharges(req.Charges), TCSPaise: req.TCSPaise}, true
}

// postBillPreview computes an unsaved bill from the body of postBill; invoice_no and bill_date are not
// read, and a line not yet complete is left out.
func (s server) postBillPreview(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	var req BillRequest
	if !decode(w, r, &req) {
		return
	}
	supplierID, ok := bodyID(w, "supplier_id", req.SupplierID)
	if !ok {
		return
	}
	lines, ok := billLines(w, req.Lines, true)
	if !ok {
		return
	}
	out, err := s.a.Commands.PreviewBill.Handle(r.Context(), command.PreviewBillCommand{TenantID: tid, SupplierID: supplierID,
		ITCEligible: itcEligible(req), InvoiceTotalPaise: req.InvoiceTotalPaise, Lines: lines,
		Charges: billCharges(req.Charges), TCSPaise: req.TCSPaise})
	if err != nil {
		s.fail(w, r, err, "preview bill")
		return
	}
	writeOK(w, billPreviewDto(out))
}

// itcEligible is true unless the body says otherwise.
func itcEligible(req BillRequest) bool { return req.ITCEligible == nil || *req.ITCEligible }

// billLines reads the body's lines; a draft may hold a line with no receipt picked yet, which is skipped.
func billLines(w http.ResponseWriter, in []BillLineRequest, draft bool) ([]command.BillLine, bool) {
	lines := make([]command.BillLine, 0, len(in))
	for i, l := range in {
		if draft && l.GRNID == "" {
			continue
		}
		grnID, ok := bodyID(w, lineField(i, "grn_id"), l.GRNID)
		if !ok {
			return nil, false
		}
		lines = append(lines, command.BillLine{GRNID: grnID, GRNLineNo: l.GRNLineNo, Qty: l.Qty, RatePaise: l.RatePaise,
			TradeDiscountBps: l.TradeDiscountBps, SchemeDiscountPaise: l.SchemeDiscountPaise, CashDiscountBps: l.CashDiscountBps})
	}
	return lines, true
}

func billCharges(in []BillChargeRequest) []bill.ChargeInput {
	charges := make([]bill.ChargeInput, 0, len(in))
	for _, c := range in {
		charges = append(charges, bill.ChargeInput{Kind: bill.ChargeKind(c.Kind), Label: c.Label, AmountPaise: c.AmountPaise, GSTRateBps: c.GSTRateBps})
	}
	return charges
}

func (s server) getBill(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "billId")
	if !ok {
		return
	}
	dto, err := s.readBill(r.Context(), tid, id)
	if err != nil {
		s.fail(w, r, err, "get bill")
		return
	}
	writeOK(w, dto)
}

func (s server) acceptVariance(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "billId")
	if !ok {
		return
	}
	var req BillVersionRequest
	if !decode(w, r, &req) {
		return
	}
	version, ok := billVersion(w, req)
	if !ok {
		return
	}
	_, err := s.a.Commands.AcceptBillVariance.Handle(r.Context(), command.AcceptBillVarianceCommand{TenantID: tid, Actor: actor, BillID: bill.ID(id), Version: version})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Bills.Read, "accept bill variance", err, func(ctx context.Context) (BillDto, error) {
		return s.readBill(ctx, tid, id)
	})
}

func (s server) cancelBill(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "billId")
	if !ok {
		return
	}
	var req ReasonRequest
	if !decode(w, r, &req) {
		return
	}
	_, err := s.a.Commands.CancelBill.Handle(r.Context(), command.CancelBillCommand{TenantID: tid, Actor: actor, Bill: bill.ID(id), Reason: req.Reason})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Bills.Read, "cancel bill", err, func(ctx context.Context) (BillDto, error) {
		return s.readBill(ctx, tid, id)
	})
}

func (s server) listBills(w http.ResponseWriter, r *http.Request) {
	q, ok := s.billsListRequest(w, r)
	if !ok {
		return
	}
	page, err := s.a.Queries.ListBills.Handle(r.Context(), q)
	if err != nil {
		s.fail(w, r, err, "list bills")
		return
	}
	writeOK(w, listOf(page, billRowDto))
}

// billsListRequest reads the list's filters and page; the list and its export share it.
func (s server) billsListRequest(w http.ResponseWriter, r *http.Request) (query.ListBillsQuery, bool) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return query.ListBillsQuery{}, false
	}
	supplierID, ok := optionalID(w, r, "supplier_id")
	if !ok {
		return query.ListBillsQuery{}, false
	}
	dates, ok := dateRange(w, r, "bill")
	if !ok {
		return query.ListBillsQuery{}, false
	}
	filter := query.BillFilter{Supplier: supplierID, Status: r.URL.Query().Get("status"), Dates: dates}
	p, ok := searchPageQuery(w, r, func(q string) pagination.Binding {
		return filter.Filtered(pagination.BindTenant(pagination.ListPurchaseBills, tid), q)
	})
	if !ok {
		return query.ListBillsQuery{}, false
	}
	return query.ListBillsQuery{TenantID: tid, Supplier: filter.Supplier, Status: filter.Status, Dates: filter.Dates, Page: p}, true
}

// today is the day the payables are aged at: the business day, or the date the caller passes as ?as_of=.
func (s server) today(w http.ResponseWriter, r *http.Request) (time.Time, bool) {
	raw := r.URL.Query().Get("as_of")
	if raw == "" {
		return company.BusinessDay(s.a.Now()), true
	}
	d, ok := dateField(w, "as_of", raw)
	return d, ok && !d.IsZero()
}

// notAfterToday refuses a document date after the business day (PUR-M6): 422 date_in_future.
func (s server) notAfterToday(w http.ResponseWriter, field string, d time.Time) bool {
	if d.After(company.BusinessDay(s.a.Now())) {
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeDateInFuture, map[string][]string{field: {"after today"}})
		return false
	}
	return true
}
