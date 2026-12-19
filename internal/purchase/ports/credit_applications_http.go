package ports

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
)

// creditApplicationRoutes registers the setting of a supplier's credit against what the company owes it (apply-credit
// spec 2026-12-14), gated by purchase.payments.record:
//
//	POST /api/v1/purchase/credit-applications                                  apply a source's credit to bills and opening payables
//	POST /api/v1/purchase/credit-applications/{applicationId}/reversals        undo one application by a reversing entry
//	GET  /api/v1/purchase/credit-applications?party_id=|source_id=|target_id=   list (keyset, newest first; purchase.payments.read)
//
// Both writes answer the source as its GET (ADR 0074): a payment or an opening payable to a holder of
// purchase.payments.read, a debit note to a holder of purchase.bills.read, else 204.
func (s server) creditApplicationRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	record := authn.RequirePermission(verifier, validator, permission.IdentityPermissions.Purchase.Payments.Record)
	mux.Handle("POST /api/v1/purchase/credit-applications", record(http.HandlerFunc(s.applyCredit)))
	mux.Handle("POST /api/v1/purchase/credit-applications/{applicationId}/reversals", record(http.HandlerFunc(s.reverseCreditApplication)))
	read := authn.RequirePermission(verifier, validator, permission.IdentityPermissions.Purchase.Payments.Read)
	mux.Handle("GET /api/v1/purchase/credit-applications", read(http.HandlerFunc(s.listCreditApplications)))
}

// applyCredit applies the source's credit to the lines in one transaction. applied_on, when given, is never after
// the business day of the clock (422 date_in_future; ?as_of= never moves it).
func (s server) applyCredit(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	author, ok := creditAuthor(w, r)
	if !ok {
		return
	}
	var req CreditApplicationRequest
	if !decode(w, r, &req) {
		return
	}
	appliedOn, ok := dateField(w, "applied_on", req.AppliedOn)
	if !ok || !s.notAfterToday(w, "applied_on", appliedOn) {
		return
	}
	partyID, ok := bodyID(w, "party_id", req.PartyID)
	if !ok {
		return
	}
	sourceID, ok := bodyID(w, "source_id", req.SourceID)
	if !ok {
		return
	}
	lines, ok := applicationLines(w, req.Applications)
	if !ok {
		return
	}
	src := command.SourceRef{Kind: creditapplication.SourceKind(req.SourceKind), ID: sourceID}
	err := s.a.Commands.ApplyCredit.Handle(r.Context(), command.ApplyCreditCommand{TenantID: tid, Author: author, PartyID: partyID,
		SourceKind: src.Kind, SourceID: src.ID, AppliedOn: appliedOn, Today: company.BusinessDay(s.a.Now()), Lines: lines})
	s.answerSource(w, r, tid, "apply credit", err, src)
}

// reverseCreditApplication undoes one application by a reversing entry with the reason.
func (s server) reverseCreditApplication(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	author, ok := creditAuthor(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "applicationId")
	if !ok {
		return
	}
	var req ReasonRequest
	if !decode(w, r, &req) {
		return
	}
	src, err := s.a.Commands.ReverseCreditApplication.Handle(r.Context(), command.ReverseCreditApplicationCommand{TenantID: tid, Author: author,
		ApplicationID: creditapplication.ID(id), Reason: req.Reason, Today: company.BusinessDay(s.a.Now())})
	s.answerSource(w, r, tid, "reverse credit application", err, src)
}

// listCreditApplications lists one supplier's, source's or target's credit applications and reversals, newest first:
// exactly one of party_id, source_id and target_id (400 invalid_filter); an id that is no UUID is 400 invalid_id (the
// purchase query-id convention, [optionalID]), and an id is read canonical.
func (s server) listCreditApplications(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	var f query.CreditApplicationFilter
	for _, q := range []struct {
		name string
		dst  *string
	}{{"party_id", &f.PartyID}, {"source_id", &f.SourceID}, {"target_id", &f.TargetID}} {
		if *q.dst, ok = optionalID(w, r, q.name); !ok {
			return
		}
	}
	p, ok := pageQuery(w, r, f.Filtered(pagination.BindTenant(pagination.ListPurchaseCreditApps, tid)))
	if !ok {
		return
	}
	page, err := s.a.Queries.ListCreditApplications.Handle(r.Context(), query.ListCreditApplicationsQuery{TenantID: tid, Filter: f, Page: p})
	if err != nil {
		s.fail(w, r, err, "list credit applications")
		return
	}
	writeOK(w, listOf(page, creditApplicationDto))
}

// answerSource answers a write on a source's credit (ADR 0074): the source as its own GET answers it, to a caller
// who holds that GET's permission, else 204.
func (s server) answerSource(w http.ResponseWriter, r *http.Request, tid tenant.ID, op string, err error, src command.SourceRef) {
	readPerm, read := s.sourceRead(tid, src)
	answerWrite(w, r, s, readPerm, op, err, read)
}

// sourceRead is the read permission and the GET of a source: the same conversion its GET route answers, so the
// bytes are equal.
func (s server) sourceRead(tid tenant.ID, src command.SourceRef) (string, func(ctx context.Context) (any, error)) {
	pu := permission.IdentityPermissions.Purchase
	switch src.Kind {
	case creditapplication.SourcePayment:
		return pu.Payments.Read, func(ctx context.Context) (any, error) { return s.readPayment(ctx, tid, src.ID) }
	case creditapplication.SourceOpening:
		return pu.Payments.Read, func(ctx context.Context) (any, error) { return s.readOpeningPayable(ctx, tid, src.ID) }
	case creditapplication.SourceDebitNote:
		return pu.Bills.Read, func(ctx context.Context) (any, error) { return s.readDebitNote(ctx, tid, src.ID) }
	}
	// a write answers only after the command accepted the kind; an unknown one was refused before any read
	return pu.Payments.Read, func(context.Context) (any, error) {
		return nil, fmt.Errorf("%w: source_kind %q", creditapplication.ErrInvalid, src.Kind)
	}
}

// creditAuthor is who writes an application, a reversal or a cancellation: the caller's membership in the company,
// or, for LeadKart staff inside an impersonation session (whose membership is the platform's), the operator person
// (authn.ImportActor, the one rule of an author who may be either). 401 without one.
func creditAuthor(w http.ResponseWriter, r *http.Request) (creditapplication.Author, bool) {
	a, ok := authn.ImportActor(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return creditapplication.Author{}, false
	}
	if a.MembershipID == uuid.Nil {
		return creditapplication.Author{OperatorPersonID: a.OperatorPersonID.String()}, true
	}
	return creditapplication.Author{MembershipID: membership.ID(a.MembershipID.String())}, true
}
