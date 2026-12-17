package ports

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// The credits of one import applied oldest first for every customer (apply credit 3): a preview of what would be
// applied and the confirmation that writes it. The import is the id the importer stamped on the openings it posted;
// both routes need the caller to see the customers (their lead scope narrows the proposal and the write alike).

const (
	errCodeImportNotFound = "import_not_found"
	errCodeNothingToApply = "nothing_to_apply"
)

// ImportCreditPreviewDto is GET /orders/imports/{importId}/credit-application-proposals.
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

// ImportCreditPartyProposal is one customer's lines.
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

// importLeadFilter is the caller's lead scope over the import's customers (the preview and the confirm use the same).
func importLeadFilter(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, op string) (ids []string,
	restricted, ok bool) {
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, op+": scope", err)
		return nil, false, false
	}
	ids, restricted, err = query.ImportLeadFilter(r.Context(), scope, a.Leads, tid)
	if err != nil {
		internal(w, log, r, op+": lead scope", err)
		return nil, false, false
	}
	return ids, restricted, true
}

// handleImportCreditPreview is GET /orders/imports/{importId}/credit-application-proposals: nothing is written. An
// import the company has no opening of is 404 import_not_found; an import with nothing to apply answers 200 with no
// party.
func handleImportCreditPreview(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		importID, ok := httpanswer.PathID(w, r, "importId")
		if !ok {
			return
		}
		leadIDs, restricted, ok := importLeadFilter(w, log, r, a, tid, "import credit preview")
		if !ok {
			return
		}
		v, err := a.Queries.ImportCreditPreview.Handle(r.Context(), query.ImportCreditPreviewQuery{TenantID: tid, ImportID: importID,
			LeadIDs: leadIDs, RestrictLeads: restricted})
		switch {
		case errors.Is(err, settlement.ErrImportNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeImportNotFound, "")
			return
		case err != nil:
			internal(w, log, r, "import credit preview", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, importCreditPreviewDto(v))
	})
}

func importCreditPreviewDto(v query.ImportCreditPreview) ImportCreditPreviewDto {
	out := ImportCreditPreviewDto{Fingerprint: v.Fingerprint, Parties: make([]ImportCreditPartyProposal, 0, len(v.Parties)),
		Totals: ImportCreditTotalsDto{Parties: v.Totals.Parties, Credits: v.Totals.Credits, BillsSettled: v.Totals.BillsSettled,
			AmountPaise: v.Totals.AmountPaise, CreditLeftPaise: v.Totals.CreditLeftPaise}}
	for _, p := range v.Parties {
		d := ImportCreditPartyProposal{PartyID: p.PartyID, PartyName: p.PartyName, AmountPaise: p.AmountPaise, CreditLeftPaise: p.CreditLeftPaise,
			Lines: make([]ImportCreditLineDto, 0, len(p.Lines))}
		for _, l := range p.Lines {
			d.Lines = append(d.Lines, ImportCreditLineDto{SourceID: l.SourceID, SourceNumber: l.SourceNumber, TargetID: l.TargetID,
				TargetNumber: l.TargetNumber, TargetDueOn: l.TargetDueOn.Format(dateLayout), AmountPaise: l.AmountPaise})
		}
		out.Parties = append(out.Parties, d)
	}
	return out
}
