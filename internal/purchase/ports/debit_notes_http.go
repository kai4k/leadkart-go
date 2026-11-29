package ports

import (
	"context"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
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
func (s server) debitNoteRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	p := permission.IdentityPermissions.Purchase.Bills
	read := authn.RequirePermission(verifier, validator, p.Read)
	manage := authn.RequirePermission(verifier, validator, p.Manage)
	mux.Handle("POST /api/v1/purchase/debit-notes", manage(http.HandlerFunc(s.issueDebitNote)))
	mux.Handle("GET /api/v1/purchase/debit-notes", read(http.HandlerFunc(s.listDebitNotes)))
	mux.Handle("GET /api/v1/purchase/debit-notes/{noteId}", read(http.HandlerFunc(s.getDebitNote)))
	mux.Handle("POST /api/v1/purchase/debit-notes/{noteId}/credit-notes", manage(http.HandlerFunc(s.recordCreditNote)))
}

func (s server) readDebitNote(ctx context.Context, tid tenant.ID, id string) (DebitNoteDto, error) {
	v, err := s.a.Queries.GetDebitNote.Handle(ctx, query.GetDebitNoteQuery{TenantID: tid, NoteID: debitnote.ID(id)})
	if err != nil {
		return DebitNoteDto{}, err
	}
	return debitNoteDto(v), nil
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
	lines := make([]debitnote.LineInput, 0, len(req.Lines))
	for _, l := range req.Lines {
		lines = append(lines, debitnote.LineInput{ProductID: l.ProductID, BatchID: l.BatchID, Description: l.Description, HSN: l.HSN,
			GSTRateBps: l.GSTRateBps, Qty: l.Qty, RatePaise: l.RatePaise})
	}
	out, err := s.a.Commands.IssueDebitNote.Handle(r.Context(), command.IssueDebitNoteCommand{TenantID: tid, Actor: actor, SupplierID: req.SupplierID,
		BillID: req.BillID, Reason: debitnote.Reason(req.Reason), Lines: lines})
	if err != nil {
		s.fail(w, r, err, "issue debit note")
		return
	}
	created(w, out.NoteID.String(), out.Number, nil)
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
	_, err := s.a.Commands.RecordCreditNote.Handle(r.Context(), command.RecordCreditNoteCommand{TenantID: tid, NoteID: debitnote.ID(id), CreditRef: req.SupplierCreditRef})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Bills.Read, "record credit note", err, func(ctx context.Context) (DebitNoteDto, error) {
		return s.readDebitNote(ctx, tid, id)
	})
}

func (s server) listDebitNotes(w http.ResponseWriter, r *http.Request) {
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
	page, err := s.a.Queries.ListDebitNotes.Handle(r.Context(), query.ListDebitNotesQuery{TenantID: tid, Supplier: supplierID, Page: p})
	if err != nil {
		s.fail(w, r, err, "list debit notes")
		return
	}
	writeOK(w, listOf(page, debitNoteRowDto))
}
