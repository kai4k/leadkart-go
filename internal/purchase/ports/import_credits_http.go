package ports

import (
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// The credits of one import applied oldest first for every supplier (apply credit 3): a preview of what would be
// applied and the confirmation that writes it. The import is the id the importer stamped on the opening payables it
// posted. Payables are company-wide by permission (purchase has no record scope), so both cover every supplier of the
// import.

// ImportCreditPreviewDto is GET /purchase/imports/{importId}/credit-application-proposals.
type ImportCreditPreviewDto struct {
	Fingerprint string                      `json:"fingerprint"`
	Totals      ImportCreditTotalsDto       `json:"totals"`
	Parties     []ImportCreditPartyProposal `json:"parties"`
}

// ImportCreditTotalsDto are the totals of a preview; credit_left_paise is the import's credit that stays on account.
type ImportCreditTotalsDto struct {
	Parties         int   `json:"parties"`
	Credits         int   `json:"credits"`
	BillsSettled    int   `json:"bills_settled"`
	AmountPaise     int64 `json:"amount_paise"`
	CreditLeftPaise int64 `json:"credit_left_paise"`
}

// ImportCreditPartyProposal is one supplier's lines.
type ImportCreditPartyProposal struct {
	PartyID         string                `json:"party_id"`
	PartyName       string                `json:"party_name"`
	AmountPaise     int64                 `json:"amount_paise"`
	CreditLeftPaise int64                 `json:"credit_left_paise"`
	Lines           []ImportCreditLineDto `json:"lines"`
}

// ImportCreditLineDto is one credit set against one bill.
type ImportCreditLineDto struct {
	SourceID     string `json:"source_id"`
	SourceNumber string `json:"source_number"`
	TargetID     string `json:"target_id"`
	TargetNumber string `json:"target_number"`
	TargetDueOn  string `json:"target_due_on"`
	AmountPaise  int64  `json:"amount_paise"`
}

// ApplyImportCreditsRequest is POST /purchase/imports/{importId}/credit-applications: the fingerprint of the preview the
// person confirmed.
type ApplyImportCreditsRequest struct {
	Fingerprint string `json:"fingerprint"`
}

// ApplyImportCreditsResponse is what the confirm wrote and the suppliers it left out (changed since the preview, or
// failed alone).
type ApplyImportCreditsResponse struct {
	AppliedParties int                      `json:"applied_parties"`
	Applications   int                      `json:"applications"`
	AmountPaise    int64                    `json:"amount_paise"`
	Skipped        []ImportCreditSkippedDto `json:"skipped"`
	// RemainingParties and NextFingerprint are set when the run used its time budget: confirm again with NextFingerprint.
	RemainingParties int    `json:"remaining_parties,omitempty"`
	NextFingerprint  string `json:"next_fingerprint,omitempty"`
}

// ImportCreditSkippedDto is a supplier the confirm left alone; reason is changed or failed.
type ImportCreditSkippedDto struct {
	PartyID   string `json:"party_id"`
	PartyName string `json:"party_name"`
	Reason    string `json:"reason"`
}

// importCreditRoutes registers the preview (purchase.payments.read) and the confirm (purchase.payments.record):
//
//	GET  /api/v1/purchase/imports/{importId}/credit-application-proposals   an import's credits applied oldest first, previewed
//	POST /api/v1/purchase/imports/{importId}/credit-applications            apply it for every supplier that has not moved
func (s server) importCreditRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	read := authn.RequirePermission(verifier, validator, permission.IdentityPermissions.Purchase.Payments.Read)
	record := authn.RequirePermission(verifier, validator, permission.IdentityPermissions.Purchase.Payments.Record)
	mux.Handle("GET /api/v1/purchase/imports/{importId}/credit-application-proposals", read(http.HandlerFunc(s.importCreditPreview)))
	mux.Handle("POST /api/v1/purchase/imports/{importId}/credit-applications", record(http.HandlerFunc(s.applyImportCredits)))
}

// importCreditPreview answers the proposal, writing nothing. An import the company has no opening payable of is 404
// import_not_found; an import with nothing to apply answers 200 with no party.
func (s server) importCreditPreview(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	importID, ok := pathID(w, r, "importId")
	if !ok {
		return
	}
	v, err := s.a.Queries.ImportCreditPreview.Handle(r.Context(), query.ImportCreditPreviewQuery{TenantID: tid, ImportID: importID, Today: company.BusinessDay(s.a.Now())})
	if err != nil {
		s.fail(w, r, err, "import credit preview")
		return
	}
	out := ImportCreditPreviewDto{Fingerprint: v.Fingerprint, Parties: make([]ImportCreditPartyProposal, 0, len(v.Parties)),
		Totals: ImportCreditTotalsDto{Parties: v.Totals.Parties, Credits: v.Totals.Credits, BillsSettled: v.Totals.BillsSettled,
			AmountPaise: v.Totals.AmountPaise, CreditLeftPaise: v.Totals.CreditLeftPaise}}
	for _, p := range v.Parties {
		d := ImportCreditPartyProposal{PartyID: p.PartyID, PartyName: p.PartyName, AmountPaise: p.AmountPaise, CreditLeftPaise: p.CreditLeftPaise,
			Lines: make([]ImportCreditLineDto, 0, len(p.Lines))}
		for _, l := range p.Lines {
			d.Lines = append(d.Lines, ImportCreditLineDto{SourceID: l.SourceID, SourceNumber: l.SourceNumber, TargetID: l.TargetID,
				TargetNumber: l.TargetNumber, TargetDueOn: l.TargetDueOn.Format(time.DateOnly), AmountPaise: l.AmountPaise})
		}
		out.Parties = append(out.Parties, d)
	}
	writeOK(w, out)
}

// applyImportCredits applies the import's credits oldest first for every supplier of the preview that has not moved,
// one transaction per supplier, answering 200 what was written and who was skipped. The author is the confirmer (a
// member, or the operator's person inside an impersonation session). A fingerprint that is not a preview's is 422
// validation_failed on `fingerprint`; an import the company has no opening payable of 404 import_not_found; nothing to
// apply 409 nothing_to_apply.
func (s server) applyImportCredits(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	author, ok := creditAuthor(w, r)
	if !ok {
		return
	}
	importID, ok := pathID(w, r, "importId")
	if !ok {
		return
	}
	var req ApplyImportCreditsRequest
	if !decode(w, r, &req) {
		return
	}
	res, err := s.a.Commands.ApplyImportCredits.Handle(r.Context(), command.ApplyImportCreditsCommand{TenantID: tid, ImportID: importID,
		Fingerprint: req.Fingerprint, Author: author, Today: company.BusinessDay(s.a.Now())})
	if err != nil {
		s.fail(w, r, err, "apply import credits")
		return
	}
	out := ApplyImportCreditsResponse{AppliedParties: res.AppliedParties, Applications: res.Applications, AmountPaise: res.AmountPaise,
		Skipped: make([]ImportCreditSkippedDto, 0, len(res.Skipped)), RemainingParties: res.Remaining, NextFingerprint: res.NextFingerprint}
	for _, sk := range res.Skipped {
		out.Skipped = append(out.Skipped, ImportCreditSkippedDto(sk))
	}
	writeOK(w, out)
}
