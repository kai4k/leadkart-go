package ports

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"io"
	"net/http"
	"net/url"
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
)

// jobWorkRoutes registers material sent to the job worker:
//
//	POST /api/v1/purchase/job-work-challans                       send material on a challan
//	GET  /api/v1/purchase/job-work-challans                       list (keyset; ?open=true&job_worker_id=)
//	GET  /api/v1/purchase/job-work-challans/{challanId}           read
//	POST /api/v1/purchase/job-work-challans/{challanId}/receipts  book a receipt against a challan
//	GET  /api/v1/purchase/job-work-balances                       what is with each job worker, per material
//	GET  /api/v1/purchase/job-work-returns                        the ITC-04 return of a period (?from=&to=)
//	GET  /api/v1/purchase/job-work-returns/export                 one ITC-04 table as CSV (?from=&to=&table=4|5A)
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
	export := authn.RequirePermission(verifier, validator, p.Export)
	mux.Handle("GET /api/v1/purchase/job-work-returns/export", authn.RejectTenantScope(read(export(http.HandlerFunc(s.exportItc04)))))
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

func (s server) listChallans(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	worker, ok := optionalID(w, r, "job_worker_id")
	if !ok {
		return
	}
	list := query.ListChallansQuery{TenantID: tid, OpenOnly: r.URL.Query().Get("open") == "true", JobWorker: worker,
		ReturnDue: r.URL.Query().Get("return_due"), Today: company.BusinessDay(s.a.Now())}
	filter, _ := list.Filter() // an unknown return_due is refused by the handler
	p, ok := searchPageQuery(w, r, func(q string) pagination.Binding {
		return filter.Filtered(pagination.BindTenant(pagination.ListPurchaseJobWork, tid), q)
	})
	if !ok {
		return
	}
	list.Page = p
	page, err := s.a.Queries.ListChallans.Handle(r.Context(), list)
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

// exportItc04 answers one ITC-04 table as a CSV file through the exporter, which reads the return inside
// an export slot. A request refused before the file starts is noted on the audit row too.
func (s server) exportItc04(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	params := itc04Params(q)
	refused := func() {
		authn.NoteExport(r.Context(), authn.ExportRecord{Format: string(tablehttp.FormatCSV), Params: params})
	}
	_, tid, ok := actorTenant(w, r)
	if !ok {
		refused()
		return
	}
	table := q.Get("table")
	if table != itc04Table4 && table != itc04Table5A {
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
	period := query.Itc04Query{TenantID: tid, From: from, To: to}
	// before the slot: a period nobody can have is not answered "busy"
	if err := period.Validate(); err != nil {
		refused()
		s.fail(w, r, err, "itc-04")
		return
	}
	tablehttp.SendFile(s.exporter, w, r, tablehttp.File{
		Name:        "itc-04-table-" + table + "-" + from.Format(time.DateOnly) + "-to-" + to.Format(time.DateOnly) + ".csv",
		ContentType: "text/csv; charset=utf-8",
		Format:      tablehttp.FormatCSV,
		Fail:        func(w http.ResponseWriter, r *http.Request, err error) { s.fail(w, r, err, "itc-04") },
	}, func(ctx context.Context, _ int) (Itc04Dto, int, error) {
		v, err := s.a.Queries.Itc04.Handle(ctx, period)
		if err != nil {
			return Itc04Dto{}, 0, err
		}
		dto := itc04Dto(v)
		_, rows := itc04Table(dto, table)
		return dto, len(rows), nil
	}, func(_ context.Context, out io.Writer, dto Itc04Dto) (int, error) {
		return writeItc04CSV(out, dto, table)
	}, noteItc04Export(params))
}

// itc04Params is what the audit keeps of an ITC-04 export, refused or not: the period and the table. The
// file is no list, so it has no spec for the exporter to read them from.
func itc04Params(q url.Values) map[string]string {
	params := tablehttp.AuditFilters(q, []string{"from", "to", "table"}, nil)
	// "5A" is a table, though not the shape of a code
	if t := q.Get("table"); t == itc04Table4 || t == itc04Table5A {
		params["table"] = t
	}
	return params
}

// noteItc04Export is the export's audit note with params.
func noteItc04Export(params map[string]string) tablehttp.Note {
	return func(ctx context.Context, o tablehttp.Outcome) {
		authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: params, Aborted: o.Aborted})
	}
}
