package ports

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/ports/exportfiles"
)

// ITC04ExportRoute asks for one ITC-04 table as a file.
const ITC04ExportRoute = exportfiles.ITC04Route

// jobWorkRoutes registers material sent to the job worker:
//
//	POST /api/v1/purchase/job-work-challans                       send material on a challan
//	GET  /api/v1/purchase/job-work-challans                       list (keyset; ?open=true&job_worker_id=)
//	GET  /api/v1/purchase/job-work-challans/{challanId}           read
//	POST /api/v1/purchase/job-work-challans/{challanId}/receipts  book a receipt against a challan
//	POST /api/v1/purchase/job-work-challans/{challanId}/cancellations  cancel a challan nothing came back on
//	POST /api/v1/purchase/job-work-challans/{challanId}/receipts/{receiptId}/cancellations  cancel a receipt
//	GET  /api/v1/purchase/job-work-balances                       what is with each job worker, per material
//	GET  /api/v1/purchase/job-work-returns                        the ITC-04 return of a period (?from=&to=)
//	POST /api/v1/purchase/job-work-returns/export                 ask for one ITC-04 table as CSV (?from=&to=&table=4|5A)
func (s server) jobWorkRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	p := permission.IdentityPermissions.Purchase.JobWork
	read := authn.RequirePermission(verifier, validator, p.Read)
	manage := authn.RequirePermission(verifier, validator, p.Manage)
	mux.Handle("POST /api/v1/purchase/job-work-challans", manage(http.HandlerFunc(s.sendJobWork)))
	mux.Handle("GET /api/v1/purchase/job-work-challans", read(http.HandlerFunc(s.listChallans)))
	mux.Handle("GET /api/v1/purchase/job-work-challans/{challanId}", read(http.HandlerFunc(s.getChallan)))
	mux.Handle("POST /api/v1/purchase/job-work-challans/{challanId}/receipts", manage(http.HandlerFunc(s.receiveJobWork)))
	mux.Handle("POST /api/v1/purchase/job-work-challans/{challanId}/cancellations", manage(http.HandlerFunc(s.cancelChallan)))
	mux.Handle("POST /api/v1/purchase/job-work-challans/{challanId}/receipts/{receiptId}/cancellations", manage(http.HandlerFunc(s.cancelChallanReceipt)))
	mux.Handle("GET /api/v1/purchase/job-work-balances", read(http.HandlerFunc(s.jobWorkBalances)))
	mux.Handle("GET /api/v1/purchase/job-work-returns", read(http.HandlerFunc(s.itc04)))
	export := authn.RequirePermission(verifier, validator, p.Export)
	mux.Handle("POST /api/v1/purchase/job-work-returns/export", authn.RejectTenantScope(read(export(http.HandlerFunc(s.exportItc04)))))
}

func (s server) readChallan(ctx context.Context, tid tenancy.ID, id string) (ChallanDto, error) {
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
	if !ok || !s.notAfterToday(w, "challan_date", date) {
		return
	}
	workerID, ok := bodyID(w, "job_worker_id", req.JobWorkerID)
	if !ok {
		return
	}
	lines := make([]command.JobWorkLine, 0, len(req.Lines))
	for i, l := range req.Lines {
		materialID, ok := bodyID(w, lineField(i, "material_id"), l.MaterialID)
		if !ok {
			return
		}
		lines = append(lines, command.JobWorkLine{MaterialID: materialID, QtySent: l.QtySent, ValuePaise: l.ValuePaise})
	}
	out, err := s.a.Commands.SendJobWork.Handle(r.Context(), command.SendJobWorkCommand{TenantID: tid, Actor: actor, JobWorkerID: workerID,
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
	if !ok || !s.notAfterToday(w, "received_on", on) {
		return
	}
	var jwDate time.Time
	if req.ChallanDate != "" {
		if jwDate, ok = dateField(w, "challan_date", req.ChallanDate); !ok {
			return
		}
	}
	grnID, ok := optionalBodyID(w, "grn_id", req.GRNID)
	if !ok {
		return
	}
	lines := make([]jobwork.ReceiptLine, 0, len(req.Lines))
	for _, l := range req.Lines {
		lines = append(lines, jobwork.ReceiptLine{LineNo: l.LineNo, QtyReturned: l.QtyReturned, QtyConsumed: l.QtyConsumed, QtyLost: l.QtyLost})
	}
	_, err := s.a.Commands.ReceiveJobWork.Handle(r.Context(), command.ReceiveJobWorkCommand{TenantID: tid, Actor: actor, ChallanID: jobwork.ID(id),
		ReceivedOn: on, ChallanRef: req.ChallanRef, ChallanDate: jwDate, NatureOfJobWork: req.NatureOfJobWork, Lines: lines,
		FGDescription: req.FGDescription, FGQty: req.FGQty, GRNID: grnID})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.JobWork.Read, "receive job work", err, func(ctx context.Context) (ChallanDto, error) {
		return s.readChallan(ctx, tid, id)
	})
}

func (s server) cancelChallan(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "challanId")
	if !ok {
		return
	}
	var req ReasonRequest
	if !decode(w, r, &req) {
		return
	}
	err := s.a.Commands.CancelJobWork.Handle(r.Context(), command.CancelJobWorkCommand{TenantID: tid, Actor: actor, ChallanID: jobwork.ID(id), Reason: req.Reason})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.JobWork.Read, "cancel job work", err, func(ctx context.Context) (ChallanDto, error) {
		return s.readChallan(ctx, tid, id)
	})
}

func (s server) cancelChallanReceipt(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "challanId")
	if !ok {
		return
	}
	// a receipt is named by its number on the challan; anything else is no receipt of it
	receiptNo, _ := strconv.Atoi(r.PathValue("receiptId"))
	var req ReasonRequest
	if !decode(w, r, &req) {
		return
	}
	err := s.a.Commands.CancelJobWorkReceipt.Handle(r.Context(), command.CancelJobWorkReceiptCommand{TenantID: tid, Actor: actor, ChallanID: jobwork.ID(id),
		ReceiptNo: receiptNo, Reason: req.Reason})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.JobWork.Read, "cancel job work receipt", err, func(ctx context.Context) (ChallanDto, error) {
		return s.readChallan(ctx, tid, id)
	})
}

func (s server) listChallans(w http.ResponseWriter, r *http.Request) {
	q, ok := s.jobWorkChallansListRequest(w, r)
	if !ok {
		return
	}
	page, err := s.a.Queries.ListChallans.Handle(r.Context(), q)
	if err != nil {
		s.fail(w, r, err, "list job-work challans")
		return
	}
	writeOK(w, listOf(page, challanRowDto))
}

// jobWorkChallansListRequest reads the list's filters and page; the list and its export share it.
func (s server) jobWorkChallansListRequest(w http.ResponseWriter, r *http.Request) (query.ListChallansQuery, bool) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return query.ListChallansQuery{}, false
	}
	worker, ok := optionalID(w, r, "job_worker_id")
	if !ok {
		return query.ListChallansQuery{}, false
	}
	list := query.ListChallansQuery{TenantID: tid, OpenOnly: r.URL.Query().Get("open") == "true", JobWorker: worker,
		ReturnDue: r.URL.Query().Get("return_due"), Today: company.BusinessDay(s.a.Now())}
	filter, _ := list.Filter() // an unknown return_due is refused by the handler
	p, ok := searchPageQuery(w, r, func(q string) pagination.Binding {
		return filter.Filtered(pagination.BindTenant(pagination.ListPurchaseJobWork, tid), q)
	})
	if !ok {
		return query.ListChallansQuery{}, false
	}
	list.Page = p
	return list, true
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
	got, err := s.a.Queries.JobWorkBalances.Handle(r.Context(), query.JobWorkBalancesQuery{TenantID: tid, JobWorker: worker})
	if err != nil {
		s.fail(w, r, err, "job-work balances")
		return
	}
	out := make([]BalanceDto, 0, len(got.Rows))
	for _, b := range got.Rows {
		out = append(out, balanceDto(b))
	}
	writeOK(w, BalancesResponse{Items: out, Truncated: got.Truncated})
}

// itc04 answers the ITC-04 return of a period, as JSON or as CSV (one file with a table column, the
// shape of the CBIC ITC-04 tables 4 and 5A). Filing stays outside LeadKart.
func (s server) itc04(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	if q.Has("format") || q.Has("table") {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidFilter,
			"the return is JSON; a table is downloaded from job-work-returns/export")
		return
	}
	dto, ok := s.readItc04(w, r, tid)
	if !ok {
		return
	}
	writeOK(w, dto)
}

// readItc04 reads the return of the query's period. It answers the request itself on failure.
func (s server) readItc04(w http.ResponseWriter, r *http.Request, tid tenancy.ID) (Itc04Dto, bool) {
	q := r.URL.Query()
	from, ok := dateField(w, "from", q.Get("from"))
	if !ok {
		return Itc04Dto{}, false
	}
	to, ok := dateField(w, "to", q.Get("to"))
	if !ok {
		return Itc04Dto{}, false
	}
	v, err := s.a.Queries.Itc04.Handle(r.Context(), query.Itc04Query{TenantID: tid, From: from, To: to})
	if err != nil {
		s.fail(w, r, err, "itc-04")
		return Itc04Dto{}, false
	}
	return itc04Dto(v), true
}

// exportItc04 records an ask for one ITC-04 table; the export job builds the file (ADR 0094). A refused
// ask is noted on the audit row too.
func (s server) exportItc04(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	note := noteItc04Export(itc04Params(q))
	refused := func() {
		note(r.Context(), tablehttp.Outcome{Format: tablehttp.FormatCSV, Refused: true})
	}
	_, tid, ok := actorTenant(w, r)
	if !ok {
		refused()
		return
	}
	table := q.Get("table")
	if table != exportfiles.ITC04Table4 && table != exportfiles.ITC04Table5A {
		refused()
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidFilter, "an export names its table: table=4 or table=5A")
		return
	}
	from, ok := dateField(w, "from", q.Get("from"))
	if !ok {
		refused()
		return
	}
	to, ok := dateField(w, "to", q.Get("to"))
	if !ok {
		refused()
		return
	}
	// refused now, not by the job
	if err := (query.Itc04Query{TenantID: tid, From: from, To: to}).Validate(); err != nil {
		refused()
		s.fail(w, r, err, "itc-04")
		return
	}
	s.exporter.Accept(w, r, s.requests, tablehttp.AcceptSpec{
		Route: ITC04ExportRoute, Name: exportfiles.ITC04Name, Formats: []tablehttp.Format{tablehttp.FormatCSV}, Note: note,
	})
}

// itc04Params is what the audit keeps of an ITC-04 export, refused or not: the period and the table. The
// file is no list, so it has no spec for the exporter to read them from.
func itc04Params(q url.Values) map[string]string {
	params := tablehttp.AuditFilters(q, []string{"from", "to", "table"}, nil)
	// "5A" is a table, though not the shape of a code
	if t := q.Get("table"); t == exportfiles.ITC04Table4 || t == exportfiles.ITC04Table5A {
		params["table"] = t
	}
	return params
}

// noteItc04Export is the export's audit note with params.
func noteItc04Export(params map[string]string) tablehttp.Note {
	return func(ctx context.Context, o tablehttp.Outcome) {
		authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: params})
	}
}
