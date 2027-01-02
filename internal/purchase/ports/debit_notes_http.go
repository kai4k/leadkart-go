package ports

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
)

// debitNoteRoutes registers returns to the supplier:
//
//	POST /api/v1/purchase/debit-notes                          issue a note (expired and damaged goods go back through return_to_maker)
//	GET  /api/v1/purchase/debit-notes                          list (keyset; ?supplier_id=)
//	GET  /api/v1/purchase/debit-notes/{noteId}                 read
//	POST /api/v1/purchase/debit-notes/{noteId}/credit-notes    record the supplier's GST credit-note number
//	POST /api/v1/purchase/debit-notes/{noteId}/retry           send a pending note's request to Inventory again
//	POST /api/v1/purchase/debit-notes/{noteId}/abandonments    stop waiting for Inventory
//	POST /api/v1/purchase/debit-notes/{noteId}/cancellations   cancel an issued note entered wrongly
func (s server) debitNoteRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	p := permission.IdentityPermissions.Purchase.Bills
	read := authn.RequirePermission(verifier, validator, p.Read)
	manage := authn.RequirePermission(verifier, validator, p.Manage)
	mux.Handle("POST /api/v1/purchase/debit-notes", manage(http.HandlerFunc(s.issueDebitNote)))
	mux.Handle("GET /api/v1/purchase/debit-notes", read(http.HandlerFunc(s.listDebitNotes)))
	mux.Handle("GET /api/v1/purchase/debit-notes/{noteId}", read(http.HandlerFunc(s.getDebitNote)))
	mux.Handle("POST /api/v1/purchase/debit-notes/{noteId}/credit-notes", manage(http.HandlerFunc(s.recordCreditNote)))
	mux.Handle("POST /api/v1/purchase/debit-notes/{noteId}/retry", manage(http.HandlerFunc(s.retryDebitNote)))
	mux.Handle("POST /api/v1/purchase/debit-notes/{noteId}/abandonments", manage(http.HandlerFunc(s.abandonDebitNote)))
	mux.Handle("POST /api/v1/purchase/debit-notes/{noteId}/cancellations", manage(http.HandlerFunc(s.cancelDebitNote)))
}

func (s server) readDebitNote(ctx context.Context, tid tenancy.ID, id string) (DebitNoteDto, error) {
	v, err := s.a.Queries.GetDebitNote.Handle(ctx, query.GetDebitNoteQuery{TenantID: tid, NoteID: debitnote.ID(id)})
	if err != nil {
		return DebitNoteDto{}, err
	}
	return debitNoteDto(v, s.a.Now()), nil
}

func (s server) issueDebitNote(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	var req DebitNoteRequest
	if !decode(w, r, &req) {
		return
	}
	supplierID, ok := bodyID(w, "supplier_id", req.SupplierID)
	if !ok {
		return
	}
	billID, ok := optionalBodyID(w, "bill_id", req.BillID)
	if !ok {
		return
	}
	lines := make([]command.DebitNoteLine, 0, len(req.Lines))
	for i, l := range req.Lines {
		batchID, ok := optionalBodyID(w, lineField(i, "batch_id"), l.BatchID)
		if !ok {
			return
		}
		productID, ok := optionalBodyID(w, lineField(i, "product_id"), l.ProductID)
		if !ok {
			return
		}
		lines = append(lines, command.DebitNoteLine{BatchID: batchID, ProductID: productID, BillLineNo: l.BillLineNo,
			Description: l.Description, Qty: l.Qty, RatePaise: l.RatePaise})
	}
	noteDate, ok := dateField(w, "note_date", req.NoteDate)
	if !ok {
		return
	}
	out, err := s.a.Commands.IssueDebitNote.Handle(r.Context(), command.IssueDebitNoteCommand{TenantID: tid, Actor: actor, SupplierID: supplierID,
		BillID: billID, Reason: debitnote.Reason(req.Reason), NoteDate: noteDate, ReasonText: req.ReasonText, Lines: lines})
	if err != nil {
		s.fail(w, r, err, "issue debit note")
		return
	}
	createdWith(w, out.NoteID.String(), out.Number, string(out.Status), nil)
}

func (s server) getDebitNote(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "noteId")
	if !ok {
		return
	}
	dto, err := s.readDebitNote(r.Context(), tid, id)
	if err != nil {
		s.fail(w, r, err, "get debit note")
		return
	}
	writeOK(w, dto)
}

func (s server) recordCreditNote(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "noteId")
	if !ok {
		return
	}
	var req CreditNoteRequest
	if !decode(w, r, &req) {
		return
	}
	date, ok := dateField(w, "credit_note_date", req.CreditNoteDate)
	if !ok {
		return
	}
	tax := make([]debitnote.CreditNoteTax, 0, len(req.Tax))
	for _, t := range req.Tax {
		tax = append(tax, debitnote.CreditNoteTax{GSTRateBps: t.GSTRateBps, TaxablePaise: t.TaxablePaise, CGSTPaise: t.CGSTPaise, SGSTPaise: t.SGSTPaise, IGSTPaise: t.IGSTPaise})
	}
	_, err := s.a.Commands.RecordCreditNote.Handle(r.Context(), command.RecordCreditNoteCommand{TenantID: tid, NoteID: debitnote.ID(id),
		CreditNote: debitnote.CreditNote{Ref: req.SupplierCreditRef, Date: date, AmountPaise: req.AmountPaise, Tax: tax}})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Bills.Read, "record credit note", err, func(ctx context.Context) (DebitNoteDto, error) {
		return s.readDebitNote(ctx, tid, id)
	})
}

func (s server) listDebitNotes(w http.ResponseWriter, r *http.Request) {
	q, ok := s.debitNotesListRequest(w, r)
	if !ok {
		return
	}
	page, err := s.a.Queries.ListDebitNotes.Handle(r.Context(), q)
	if err != nil {
		s.fail(w, r, err, "list debit notes")
		return
	}
	writeOK(w, listOf(page, debitNoteRowDto(s.a.Now())))
}

// debitNotesListRequest reads the list's filters and page; the list and its export share it.
func (s server) debitNotesListRequest(w http.ResponseWriter, r *http.Request) (query.ListDebitNotesQuery, bool) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return query.ListDebitNotesQuery{}, false
	}
	supplierID, ok := optionalID(w, r, "supplier_id")
	if !ok {
		return query.ListDebitNotesQuery{}, false
	}
	p, ok := searchPageQuery(w, r, func(q string) pagination.Binding {
		return query.DebitNotesFiltered(pagination.BindTenant(pagination.ListPurchaseDebitNotes, tid), supplierID, q)
	})
	if !ok {
		return query.ListDebitNotesQuery{}, false
	}
	return query.ListDebitNotesQuery{TenantID: tid, Supplier: supplierID, Page: p}, true
}

// retryDebitNote is "Try again" of a pending goods-return note whose answer is late: the request goes to Inventory
// again, as it was and under the same id, so the units go back once. A note that is no longer pending answers 409
// not_pending.
func (s server) retryDebitNote(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "noteId")
	if !ok {
		return
	}
	err := s.a.Commands.ResendStockRequest.Handle(r.Context(), command.ResendStockRequestCommand{TenantID: tid, Note: debitnote.ID(id)})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Bills.Read, "retry debit note", err, func(ctx context.Context) (DebitNoteDto, error) {
		return s.readDebitNote(ctx, tid, id)
	})
}

// abandonDebitNote stops waiting for Inventory's answer to a pending note, as abandonReceipt does for a receipt.
func (s server) abandonDebitNote(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "noteId")
	if !ok {
		return
	}
	err := s.a.Commands.AbandonStockRequest.Handle(r.Context(), command.AbandonStockRequestCommand{TenantID: tid, Note: debitnote.ID(id), Actor: actor})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Bills.Read, "abandon debit note", err, func(ctx context.Context) (DebitNoteDto, error) {
		return s.readDebitNote(ctx, tid, id)
	})
}

// cancelDebitNote cancels an issued note entered wrongly.
func (s server) cancelDebitNote(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "noteId")
	if !ok {
		return
	}
	var req ReasonRequest
	if !decode(w, r, &req) {
		return
	}
	err := s.a.Commands.CancelDebitNote.Handle(r.Context(), command.CancelDebitNoteCommand{TenantID: tid, Actor: actor, NoteID: debitnote.ID(id), Reason: req.Reason})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Bills.Read, "cancel debit note", err, func(ctx context.Context) (DebitNoteDto, error) {
		return s.readDebitNote(ctx, tid, id)
	})
}
