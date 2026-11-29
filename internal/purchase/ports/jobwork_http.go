package ports

import (
	"context"
	"encoding/csv"
	"net/http"
	"strconv"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
)

// jobWorkRoutes registers material sent to the job worker:
//
//	POST /api/v1/purchase/job-work-challans                       send material on a challan
//	GET  /api/v1/purchase/job-work-challans                       list (keyset; ?open=true&job_worker_id=)
//	GET  /api/v1/purchase/job-work-challans/{challanId}           read
//	POST /api/v1/purchase/job-work-challans/{challanId}/receipts  book a receipt against a challan
//	GET  /api/v1/purchase/job-work-balances                       what is with each job worker, per material
//	GET  /api/v1/purchase/job-work-returns                        the ITC-04 return of a period (?from=&to=&format=json|csv)
func (s server) jobWorkRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	p := permission.IdentityPermissions.Purchase.JobWork
	read := authn.RequirePermission(verifier, validator, p.Read)
	manage := authn.RequirePermission(verifier, validator, p.Manage)
	mux.Handle("POST /api/v1/purchase/job-work-challans", manage(http.HandlerFunc(s.sendJobWork)))
	mux.Handle("GET /api/v1/purchase/job-work-challans", read(http.HandlerFunc(s.listChallans)))
	mux.Handle("GET /api/v1/purchase/job-work-challans/{challanId}", read(http.HandlerFunc(s.getChallan)))
	mux.Handle("POST /api/v1/purchase/job-work-challans/{challanId}/receipts", manage(http.HandlerFunc(s.receiveJobWork)))
	mux.Handle("GET /api/v1/purchase/job-work-balances", read(http.HandlerFunc(s.jobWorkBalances)))
	mux.Handle("GET /api/v1/purchase/job-work-returns", read(http.HandlerFunc(s.itc04)))
}

func (s server) readChallan(ctx context.Context, tid tenant.ID, id string) (ChallanDto, error) {
	v, err := s.a.Queries.GetChallan.Handle(ctx, query.GetChallanQuery{TenantID: tid, ChallanID: jobwork.ID(id)})
	if err != nil {
		return ChallanDto{}, err
	}
	return challanDto(v), nil
}

func (s server) sendJobWork(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	var req ChallanRequest
	if !decode(w, r, &req) {
		return
	}
	date, ok := dateField(w, "challan_date", req.ChallanDate)
	if !ok {
		return
	}
	lines := make([]command.JobWorkLine, 0, len(req.Lines))
	for _, l := range req.Lines {
		lines = append(lines, command.JobWorkLine{MaterialID: l.MaterialID, QtySent: l.QtySent, ValuePaise: l.ValuePaise})
	}
	out, err := s.a.Commands.SendJobWork.Handle(r.Context(), command.SendJobWorkCommand{TenantID: tid, Actor: actor, JobWorkerID: req.JobWorkerID,
		ChallanDate: date, Purpose: req.Purpose, Lines: lines})
	if err != nil {
		s.fail(w, r, err, "send job work")
		return
	}
	created(w, out.ChallanID.String(), out.Number, nil)
}

func (s server) getChallan(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "challanId")
	if !ok {
		return
	}
	dto, err := s.readChallan(r.Context(), tid, id)
	if err != nil {
		s.fail(w, r, err, "get job-work challan")
		return
	}
	writeOK(w, dto)
}

func (s server) receiveJobWork(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "challanId")
	if !ok {
		return
	}
	var req ChallanReceiptRequest
	if !decode(w, r, &req) {
		return
	}
	on, ok := dateField(w, "received_on", req.ReceivedOn)
	if !ok {
		return
	}
	lines := make([]jobwork.ReceiptLine, 0, len(req.Lines))
	for _, l := range req.Lines {
		lines = append(lines, jobwork.ReceiptLine{LineNo: l.LineNo, QtyReturned: l.QtyReturned, QtyConsumed: l.QtyConsumed})
	}
	_, err := s.a.Commands.ReceiveJobWork.Handle(r.Context(), command.ReceiveJobWorkCommand{TenantID: tid, Actor: actor, ChallanID: jobwork.ID(id),
		ReceivedOn: on, ChallanRef: req.ChallanRef, Lines: lines, FGDescription: req.FGDescription, FGQty: req.FGQty, GRNID: req.GRNID})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.JobWork.Read, "receive job work", err, func(ctx context.Context) (ChallanDto, error) {
		return s.readChallan(ctx, tid, id)
	})
}

func (s server) listChallans(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	p, ok := pageQuery(w, r)
	if !ok {
		return
	}
	worker, ok := optionalID(w, r, "job_worker_id")
	if !ok {
		return
	}
	page, err := s.a.Queries.ListChallans.Handle(r.Context(), query.ListChallansQuery{TenantID: tid, OpenOnly: r.URL.Query().Get("open") == "true", JobWorker: worker, Page: p})
	if err != nil {
		s.fail(w, r, err, "list job-work challans")
		return
	}
	writeOK(w, listOf(page, challanRowDto))
}

func (s server) jobWorkBalances(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	worker, ok := optionalID(w, r, "job_worker_id")
	if !ok {
		return
	}
	rows, err := s.a.Queries.JobWorkBalances.Handle(r.Context(), query.JobWorkBalancesQuery{TenantID: tid, JobWorker: worker})
	if err != nil {
		s.fail(w, r, err, "job-work balances")
		return
	}
	out := make([]BalanceDto, 0, len(rows))
	for _, b := range rows {
		out = append(out, balanceDto(b))
	}
	writeOK(w, BalancesResponse{Items: out})
}

// itc04 answers the ITC-04 return of a period, as JSON or as CSV (one file with a table column, the
// shape of the CBIC ITC-04 tables 4 and 5A). Filing stays outside LeadKart.
func (s server) itc04(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	from, ok := dateField(w, "from", q.Get("from"))
	if !ok {
		return
	}
	to, ok := dateField(w, "to", q.Get("to"))
	if !ok {
		return
	}
	format := q.Get("format")
	if format != "" && format != "json" && format != "csv" {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidFilter, "format must be json or csv")
		return
	}
	v, err := s.a.Queries.Itc04.Handle(r.Context(), query.Itc04Query{TenantID: tid, From: from, To: to})
	if err != nil {
		s.fail(w, r, err, "itc-04")
		return
	}
	dto := itc04Dto(v)
	if format != "csv" {
		writeOK(w, dto)
		return
	}
	writeItc04CSV(w, dto)
}

// itc04Header is the column row of the CSV: the first column names the ITC-04 table of the row.
var itc04Header = []string{"table", "job_worker_gstin", "job_worker_state_code", "job_worker", "challan_no", "challan_date",
	"receipt_no", "receipt_date", "receipt_ref", "description", "hsn", "uqc", "quantity", "taxable_value_paise", "quantity_consumed"}

func writeItc04CSV(w http.ResponseWriter, d Itc04Dto) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="itc-04-`+d.From+`-to-`+d.To+`.csv"`)
	cw := csv.NewWriter(w)
	_ = cw.Write(itc04Header)
	for _, x := range d.Sent {
		_ = cw.Write([]string{"4", x.GSTIN, x.StateCode, x.JobWorker, x.ChallanNo, x.ChallanDate, "", "", "", x.Description, x.HSN, x.UQC,
			strconv.FormatInt(x.Qty, 10), strconv.FormatInt(x.ValuePaise, 10), ""})
	}
	for _, x := range d.Received {
		_ = cw.Write([]string{"5A", x.GSTIN, x.StateCode, x.JobWorker, x.ChallanNo, x.ChallanDate, strconv.Itoa(x.ReceiptNo), x.ReceivedOn, x.ReceiptRef,
			x.Description, x.HSN, x.UQC, strconv.FormatInt(x.QtyReturned, 10), "", strconv.FormatInt(x.QtyConsumed, 10)})
	}
	cw.Flush()
}
