package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
)

const (
	errCodeInvalidChequeID   = "invalid_cheque_id"
	errCodeChequeNotFound    = "cheque_not_found"
	errCodeInvalidChequeView = "invalid_cheque_view"
	errCodeChequeDuplicate   = "cheque_duplicate"
	errCodeChequeStale       = "cheque_stale"
	errCodeChequeNotDue      = "cheque_not_due"
	errCodeAllocationExceeds = "allocation_exceeds_amount"
	errCodeAllocationOrder   = "allocation_order_invalid"
	// errCodeChequeOrderCancelled: a bounced cheque re-presented while an order it pays is cancelled (re-allocate it first)
	errCodeChequeOrderCancelled = "cheque_order_cancelled"
	errCodeInvalidChequeState   = "invalid_cheque_transition"
	errCodeInvalidChequeDate    = "invalid_date"
	errCodeChargeNeedsOrder     = "bounce_charge_needs_order"
	errCodeClearedLineFixed     = "cheque_allocation_fixed"
	errCodeChequeUseRegister    = "cheque_payment_use_register"
)

func parseChequeID(w http.ResponseWriter, r *http.Request) (cheque.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("chequeId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidChequeID, "chequeId must be a UUID")
		return "", false
	}
	return cheque.ID(id), true
}

// parseDate reads an optional calendar date; ok=false after writing a 400.
func parseDate(w http.ResponseWriter, field, raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, true
	}
	d, err := time.Parse(dateLayout, raw)
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidChequeDate, field+" must be a date, YYYY-MM-DD")
		return time.Time{}, false
	}
	return d, true
}

func dateStr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.Format(dateLayout)
	return &s
}

func chequeToDto(v query.ChequeView) ChequeDto {
	c := v.Cheque
	out := ChequeDto{
		ID: c.ID().String(), CustomerLeadID: c.CustomerLeadID(), CustomerName: v.CustomerName, Number: c.Number(),
		DraweeBank: c.DraweeBank(), DraweeIFSC: c.DraweeIFSC(), DraweeMICR: c.DraweeMICR(), DrawerName: c.DrawerName(),
		AmountPaise: c.AmountPaise(), ChequeDate: c.ChequeDate().Format(dateLayout), ReceivedOn: c.ReceivedOn().Format(dateLayout),
		State: string(c.State()), Presentations: c.Presentations(), PostDated: v.PostDated, StaleOn: v.StaleOn.Format(dateLayout),
		DaysToDate: v.DaysToDate, DaysToStale: v.DaysToStale, DepositedOn: dateStr(c.DepositedOn()), ClearedOn: dateStr(c.ClearedOn()),
		BouncedOn: dateStr(c.BouncedOn()), ReturnedOn: dateStr(c.ReturnedOn()), ReturnedReason: c.ReturnedReason(), Notes: c.Notes(),
		UnallocatedPaise: c.UnallocatedPaise(), Allocations: []ChequeAllocationDto{}, Returns: []ChequeReturnDto{},
		Corrections: []ChequeCorrectionDto{},
	}
	for _, x := range c.Corrections() {
		out.Corrections = append(out.Corrections, ChequeCorrectionDto{
			Step: string(x.Step), Presentation: x.Presentation, UndoneDate: x.UndoneDate.Format(dateLayout), Reason: x.Reason,
			CorrectedByMembership: x.By.String(), CorrectedAt: x.At.UTC().Format(time.RFC3339),
		})
	}
	for _, a := range c.Allocations() {
		ref := v.OrderRefs[a.OrderID]
		out.Allocations = append(out.Allocations, ChequeAllocationDto{
			OrderID: a.OrderID, AmountPaise: a.AmountPaise, OrderNumber: ref.OrderNumber, InvoiceNumber: ref.InvoiceNumber,
		})
	}
	for _, x := range c.Returns() {
		var charged *string
		if x.ChargedOrderID != "" {
			charged = &x.ChargedOrderID
		}
		out.Returns = append(out.Returns, ChequeReturnDto{
			ChargedOrderID: charged,
			Presentation:   x.Presentation, Reason: string(x.Reason), S138Eligible: x.S138Eligible, MemoReceivedOn: x.MemoReceivedOn.Format(dateLayout),
			BankChargePaise: x.BankChargePaise, CustomerChargePaise: x.CustomerChargePaise, NoticeSentOn: dateStr(x.NoticeSentOn),
			NoticeServedOn: dateStr(x.NoticeServedOn), SettledOn: dateStr(x.SettledOn), ComplaintFiledOn: dateStr(x.ComplaintFiledOn),
		})
	}
	if l := v.Legal; l != nil {
		dto := ChequeLegalDto{Stage: string(l.Stage), PaymentDueBy: dateStr(l.PaymentDueBy), ComplaintFrom: dateStr(l.ComplaintFrom), ComplaintBy: dateStr(l.ComplaintBy)}
		if l.Stage != cheque.StageNotEligible {
			nd := l.NoticeDueBy
			dto.NoticeDueBy = dateStr(&nd)
		}
		if l.NextDeadline != nil {
			dto.NextDeadline, dto.NextDeadlineOf = dateStr(l.NextDeadline), string(l.NextDeadlineOf)
			days := v.LegalDaysLeft
			dto.DaysLeft = &days
		}
		out.Legal = &dto
	}
	return out
}

func readChequeView(ctx context.Context, a app.Application, tid tenancy.ID, id cheque.ID) (query.ChequeView, error) {
	scope, err := orderScope(ctx, a)
	if err != nil {
		return query.ChequeView{}, err
	}
	return a.Queries.GetCheque.Handle(ctx, query.GetChequeQuery{TenantID: tid, ChequeID: id, Scope: scope})
}

func mapChequeError(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	var onSlip *command.ChequeOnOpenSlipError
	switch {
	case errors.As(err, &onSlip):
		httpanswer.WriteJSON(w, http.StatusConflict, ChequeOnOpenSlipProblem{
			Problem: httpanswer.Problem{
				Type: httpanswer.ProblemType(errCodeChequeOnOpenSlip), Title: http.StatusText(http.StatusConflict), Status: http.StatusConflict,
				Detail: "the cheque is on draft slip " + onSlip.SlipNumber, Error: errCodeChequeOnOpenSlip, Message: "the cheque is on draft slip " + onSlip.SlipNumber,
			},
			SlipNumber: onSlip.SlipNumber,
		})
	case errors.Is(err, cheque.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeChequeNotFound, "")
	case errors.Is(err, cheque.ErrDuplicate):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeChequeDuplicate, "")
	case errors.Is(err, cheque.ErrInvalidTransition):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeInvalidChequeState, err.Error())
	case errors.Is(err, cheque.ErrStale):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeChequeStale, "")
	case errors.Is(err, cheque.ErrNotDue):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeChequeNotDue, "")
	case errors.Is(err, cheque.ErrAllocationExceeds):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeAllocationExceeds, "")
	case errors.Is(err, command.ErrAllocationOrder):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeAllocationOrder, "")
	case errors.Is(err, command.ErrChequeOrderCancelled):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeChequeOrderCancelled, "an order the cheque pays is cancelled: re-allocate the cheque before presenting it again")
	case errors.Is(err, cheque.ErrClearedLineFixed):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeClearedLineFixed, "the cheque has cleared: its allocated lines are fixed; only the unallocated rest can go to other orders")
	case errors.Is(err, cheque.ErrChargeNeedsOrder):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeChargeNeedsOrder, "name the order that owes the bounce charge (charged_order_id), or waive it with customer_charge_paise 0")
	case errors.Is(err, command.ErrFutureDate):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidChequeDate, err.Error())
	case errors.Is(err, cheque.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
	default:
		internal(w, log, r, op, err)
	}
}

func handleListCheques(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, ok := chequesListRequest(w, r, log, a)
		if !ok {
			return
		}
		page, err := a.Queries.ListCheques.Handle(r.Context(), q)
		if errors.Is(err, query.ErrCustomerSearchTooBroad) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooBroad, "that name matches too many customers: type more of it")
			return
		}
		if err != nil {
			internal(w, log, r, "list cheques", err)
			return
		}
		out := ListChequesResponse{Items: make([]ChequeDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: q.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, chequeToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleGetCheque(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseChequeID(w, r)
		if !ok {
			return
		}
		v, err := readChequeView(r.Context(), a, tid, id)
		if err != nil {
			mapChequeError(w, log, r, "get cheque", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, chequeToDto(v))
	})
}

func answerCheque(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id cheque.ID, op string, status int, cmdErr error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[ChequeDto]{
		Log: log, What: "orders: read cheque after " + op, Status: status, CreatedID: id.String(), Err: cmdErr,
		MapErr: func(w http.ResponseWriter, err error) { mapChequeError(w, log, r, op, err) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Payments.Read)
		},
		Read: func(ctx context.Context) (ChequeDto, error) {
			v, err := readChequeView(ctx, a, tid, id)
			return chequeToDto(v), err
		},
		Hidden:    func(err error) bool { return errors.Is(err, cheque.ErrNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

// chequeWrite is the shell every lifecycle write shares: caller, id, body, then the cheque must
// be in the caller's lead scope (404 otherwise, before any 409 or 422), then the command.
func chequeWrite[Req any](log *slog.Logger, a app.Application, op string, run func(ctx context.Context, tid tenancy.ID, id cheque.ID, by memberid.ID, req Req, dates func(field, raw string) (time.Time, bool)) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseChequeID(w, r)
		if !ok {
			return
		}
		var req Req
		if r.ContentLength != 0 && !decode(w, r, &req) {
			return
		}
		failed := false
		dates := func(field, raw string) (time.Time, bool) {
			d, ok := parseDate(w, field, raw)
			failed = failed || !ok
			return d, ok
		}
		// the command parses the dates it needs through dates(); a bad one has already answered 400
		// a light scope probe (the row and the lead scope), not the whole GET (RCV-M5)
		scope, err := orderScope(r.Context(), a)
		if err == nil {
			err = a.Queries.GetCheque.InScope(r.Context(), query.GetChequeQuery{TenantID: tid, ChequeID: id, Scope: scope})
		}
		if err != nil {
			mapChequeError(w, log, r, op+": scope", err)
			return
		}
		cmdErr := run(r.Context(), tid, id, actor, req, dates)
		if failed {
			return
		}
		answerCheque(w, log, r, a, tid, id, op, http.StatusOK, cmdErr)
	})
}

func handleRecordCheque(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		var req RecordChequeRequest
		if !decode(w, r, &req) {
			return
		}
		leadID, ok := authn.CanonicalID(req.CustomerLeadID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCustomerLead, "customer_lead_id must be a UUID")
			return
		}
		chequeDate, ok := parseDate(w, "cheque_date", req.ChequeDate)
		if !ok {
			return
		}
		if chequeDate.IsZero() {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, "cheque_date is required")
			return
		}
		receivedOn, ok := parseDate(w, "received_on", req.ReceivedOn)
		if !ok {
			return
		}
		if !requireLeadInScope(w, log, r, a, tid, leadID, "record cheque") {
			return
		}
		id, err := a.Commands.RecordCheque.Handle(r.Context(), command.RecordChequeCommand{
			TenantID: tid, CustomerLeadID: leadID, Number: req.Number, DraweeBank: req.DraweeBank, DraweeIFSC: req.DraweeIFSC,
			DraweeMICR: req.DraweeMICR, DrawerName: req.DrawerName, AmountPaise: req.AmountPaise, ChequeDate: chequeDate,
			ReceivedOn: receivedOn, Notes: req.Notes, Allocations: allocationInputs(req.Allocations), By: actor,
		})
		answerCheque(w, log, r, a, tid, id, "record cheque", http.StatusCreated, err)
	})
}

// handleRecordChequeSeries is POST /orders/cheque-series: several PDCs of one drawer in one transaction
// (any refused cheque refuses the series). It answers 201 {ids}: the route's own envelope for a create of
// many (ADR 0074); the web reads them through the lists it refreshes.
func handleRecordChequeSeries(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		var req RecordChequeSeriesRequest
		if !decode(w, r, &req) {
			return
		}
		leadID, ok := authn.CanonicalID(req.CustomerLeadID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCustomerLead, "customer_lead_id must be a UUID")
			return
		}
		receivedOn, ok := parseDate(w, "received_on", req.ReceivedOn)
		if !ok {
			return
		}
		items := make([]command.SeriesCheque, 0, len(req.Cheques))
		for _, c := range req.Cheques {
			date, ok := parseDate(w, "cheques[].cheque_date", c.ChequeDate)
			if !ok {
				return
			}
			if date.IsZero() {
				httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, "every cheque needs a cheque_date")
				return
			}
			items = append(items, command.SeriesCheque{Number: c.Number, ChequeDate: date, AmountPaise: c.AmountPaise, Allocations: allocationInputs(c.Allocations)})
		}
		if !requireLeadInScope(w, log, r, a, tid, leadID, "record cheque series") {
			return
		}
		res, err := a.Commands.RecordChequeSeries.Handle(r.Context(), command.RecordChequeSeriesCommand{
			TenantID: tid, CustomerLeadID: leadID, DraweeBank: req.DraweeBank, DraweeIFSC: req.DraweeIFSC, DraweeMICR: req.DraweeMICR,
			DrawerName: req.DrawerName, ReceivedOn: receivedOn, Notes: req.Notes, Cheques: items, By: actor,
		})
		if err != nil {
			mapChequeError(w, log, r, "record cheque series", err)
			return
		}
		out := RecordChequeSeriesResponse{IDs: make([]string, len(res.ChequeIDs))}
		for i, id := range res.ChequeIDs {
			out.IDs[i] = id.String()
		}
		httpanswer.WriteJSON(w, http.StatusCreated, out)
	})
}

func allocationInputs(in []ChequeAllocationDto) []command.AllocationInput {
	out := make([]command.AllocationInput, len(in))
	for i, x := range in {
		out[i] = command.AllocationInput{OrderID: x.OrderID, AmountPaise: x.AmountPaise}
	}
	return out
}

func handleSetChequeAllocations(log *slog.Logger, a app.Application) http.Handler {
	return chequeWrite(log, a, "set cheque allocations", func(ctx context.Context, tid tenancy.ID, id cheque.ID, by memberid.ID, req SetChequeAllocationsRequest, _ func(string, string) (time.Time, bool)) error {
		return a.Commands.SetChequeAllocations.Handle(ctx, command.SetChequeAllocationsCommand{TenantID: tid, ChequeID: id, Allocations: allocationInputs(req.Allocations), By: by})
	})
}

func handleDepositCheque(log *slog.Logger, a app.Application) http.Handler {
	return chequeWrite(log, a, "deposit cheque", func(ctx context.Context, tid tenancy.ID, id cheque.ID, _ memberid.ID, req ChequeDayRequest, dates func(string, string) (time.Time, bool)) error {
		on, ok := dates("on", req.On)
		if !ok {
			return nil
		}
		return a.Commands.DepositCheque.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id, On: on})
	})
}

func handleClearCheque(log *slog.Logger, a app.Application) http.Handler {
	return chequeWrite(log, a, "clear cheque", func(ctx context.Context, tid tenancy.ID, id cheque.ID, by memberid.ID, req ChequeDayRequest, dates func(string, string) (time.Time, bool)) error {
		on, ok := dates("on", req.On)
		if !ok {
			return nil
		}
		return a.Commands.ClearCheque.Handle(ctx, command.ClearChequeCommand{TenantID: tid, ChequeID: id, On: on, By: by})
	})
}

func handleBounceCheque(log *slog.Logger, a app.Application) http.Handler {
	return chequeWrite(log, a, "bounce cheque", func(ctx context.Context, tid tenancy.ID, id cheque.ID, by memberid.ID, req BounceChequeRequest, dates func(string, string) (time.Time, bool)) error {
		on, ok := dates("on", req.On)
		if !ok {
			return nil
		}
		memo, ok := dates("memo_received_on", req.MemoReceivedOn)
		if !ok {
			return nil
		}
		charged := ""
		if req.ChargedOrderID != "" {
			if charged, ok = authn.CanonicalID(req.ChargedOrderID); !ok {
				return command.ErrAllocationOrder // not an order of this customer
			}
		}
		return a.Commands.BounceCheque.Handle(ctx, command.BounceChequeCommand{
			TenantID: tid, ChequeID: id, On: on, Reason: cheque.ReturnReason(req.Reason), MemoReceivedOn: memo,
			BankChargePaise: req.BankChargePaise, CustomerChargePaise: req.CustomerChargePaise, ChargedOrderID: charged, By: by,
		})
	})
}

func handleRepresentCheque(log *slog.Logger, a app.Application) http.Handler {
	return chequeWrite(log, a, "re-present cheque", func(ctx context.Context, tid tenancy.ID, id cheque.ID, by memberid.ID, req ChequeDayRequest, dates func(string, string) (time.Time, bool)) error {
		on, ok := dates("on", req.On)
		if !ok {
			return nil
		}
		return a.Commands.RepresentCheque.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id, On: on, By: by})
	})
}

func handleReturnCheque(log *slog.Logger, a app.Application) http.Handler {
	return chequeWrite(log, a, "return cheque", func(ctx context.Context, tid tenancy.ID, id cheque.ID, _ memberid.ID, req ReturnChequeRequest, dates func(string, string) (time.Time, bool)) error {
		on, ok := dates("on", req.On)
		if !ok {
			return nil
		}
		return a.Commands.ReturnCheque.Handle(ctx, command.ReturnChequeCommand{TenantID: tid, ChequeID: id, On: on, Reason: req.Reason})
	})
}

func handleChequeNotice(log *slog.Logger, a app.Application) http.Handler {
	return chequeWrite(log, a, "cheque notice", func(ctx context.Context, tid tenancy.ID, id cheque.ID, by memberid.ID, req ChequeNoticeRequest, dates func(string, string) (time.Time, bool)) error {
		sent, ok := dates("sent_on", req.SentOn)
		if !ok {
			return nil
		}
		served, ok := dates("served_on", req.ServedOn)
		if !ok {
			return nil
		}
		var servedPtr *time.Time
		if !served.IsZero() {
			servedPtr = &served
		}
		return a.Commands.ChequeNotice.Handle(ctx, command.ChequeNoticeCommand{TenantID: tid, ChequeID: id, SentOn: sent, ServedOn: servedPtr, By: by})
	})
}

func handleFileChequeComplaint(log *slog.Logger, a app.Application) http.Handler {
	return chequeWrite(log, a, "file cheque complaint", func(ctx context.Context, tid tenancy.ID, id cheque.ID, by memberid.ID, req ChequeComplaintRequest, dates func(string, string) (time.Time, bool)) error {
		on, ok := dates("filed_on", req.FiledOn)
		if !ok {
			return nil
		}
		return a.Commands.FileChequeComplaint.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id, On: on, By: by})
	})
}

func handleSettleCheque(log *slog.Logger, a app.Application) http.Handler {
	return chequeWrite(log, a, "settle cheque", func(ctx context.Context, tid tenancy.ID, id cheque.ID, by memberid.ID, req ChequeDayRequest, dates func(string, string) (time.Time, bool)) error {
		on, ok := dates("on", req.On)
		if !ok {
			return nil
		}
		return a.Commands.SettleCheque.Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: id, On: on, By: by})
	})
}

type chequeStepUndoer interface {
	Handle(context.Context, command.UndoChequeCommand) error
}

// handleUndoChequeStep is the shell of the three ways a wrongly recorded step is taken back.
func handleUndoChequeStep(log *slog.Logger, a app.Application, op string, h chequeStepUndoer) http.Handler {
	return chequeWrite(log, a, op, func(ctx context.Context, tid tenancy.ID, id cheque.ID, by memberid.ID, req UndoChequeStepRequest, _ func(string, string) (time.Time, bool)) error {
		return h.Handle(ctx, command.UndoChequeCommand{TenantID: tid, ChequeID: id, Reason: req.Reason, By: by})
	})
}

// chequesListRequest reads the cheque register's parameters and the caller's lead scope; false when it has answered.
func chequesListRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (query.ListChequesPageQuery, bool) {
	var none query.ListChequesPageQuery
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return none, false
	}
	p, ok := parseChequeList(w, r, log, pagination.BindTenant(pagination.ListOrdersCheques, tid))
	if !ok {
		return none, false
	}
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, "list cheques: resolve scope", err)
		return none, false
	}
	return query.ListChequesPageQuery{
		TenantID: tid, Cursor: p.cursor, PageSize: p.pageSize, View: p.view, CustomerLeadID: p.customerLeadID, Customer: p.customer, Scope: scope,
		Sort: p.sort, Dated: p.dated, Amount: p.amount, Bank: p.bank, Number: p.number,
	}, true
}
