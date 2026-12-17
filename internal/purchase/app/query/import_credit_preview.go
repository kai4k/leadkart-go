package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
)

// ImportCreditPreviewQuery is the input of GET /purchase/imports/{importId}/credit-application-proposals.
type ImportCreditPreviewQuery struct {
	TenantID tenant.ID
	ImportID string
	// Today is the company's business day: documents dated after it are left out of the proposal, as the confirm leaves them out.
	Today time.Time
}

// PreviewTotals are the totals of a preview (apply credit 3).
type PreviewTotals struct {
	Parties         int
	Credits         int
	BillsSettled    int
	AmountPaise     int64
	CreditLeftPaise int64
}

// PreviewLine is one line of a supplier's proposal.
type PreviewLine struct {
	SourceID, SourceNumber string
	TargetID, TargetNumber string
	TargetDueOn            time.Time
	AmountPaise            int64
}

// PreviewParty is a supplier with at least one line.
type PreviewParty struct {
	PartyID         string
	PartyName       string
	AmountPaise     int64
	CreditLeftPaise int64
	Lines           []PreviewLine
}

// ImportCreditPreview is the answer: the fingerprint of the state read, the totals and the suppliers with a line.
type ImportCreditPreview struct {
	Fingerprint string
	Totals      PreviewTotals
	Parties     []PreviewParty
}

// ImportCreditPreviewHandler proposes an import's credits applied oldest first for every supplier, from one unlocked
// read of the import's opening payables (the confirm re-reads each supplier under its money lock). Payables are
// company-wide by permission (there is no record scope on suppliers), so the proposal covers every supplier.
type ImportCreditPreviewHandler struct {
	imports creditapplication.ImportReader
	names   SupplierNamer
}

// NewImportCreditPreviewHandler wires the handler.
func NewImportCreditPreviewHandler(imports creditapplication.ImportReader, names SupplierNamer) ImportCreditPreviewHandler {
	if imports == nil || names == nil {
		panic("query: NewImportCreditPreviewHandler needs the import reader and the supplier names")
	}
	return ImportCreditPreviewHandler{imports: imports, names: names}
}

// Handle answers the preview; [settlement.ErrImportNotFound] when the company has no opening payable of the import.
func (h ImportCreditPreviewHandler) Handle(ctx context.Context, q ImportCreditPreviewQuery) (ImportCreditPreview, error) {
	if q.TenantID.IsZero() || q.ImportID == "" {
		return ImportCreditPreview{}, errors.New("purchase import_credit_preview: tenant and import id required")
	}
	docs, err := h.imports.ImportDocuments(ctx, q.TenantID, q.ImportID)
	if err != nil {
		return ImportCreditPreview{}, fmt.Errorf("purchase import_credit_preview: %w", err)
	}
	p, err := settlement.ProposeImport(docs, q.Today)
	if err != nil {
		return ImportCreditPreview{}, fmt.Errorf("purchase import_credit_preview: %w", err)
	}
	out := ImportCreditPreview{Fingerprint: p.Fingerprint, Parties: make([]PreviewParty, 0, len(p.Parties)),
		Totals: PreviewTotals{Parties: len(p.Parties), Credits: p.Credits, BillsSettled: p.BillsSettled, AmountPaise: p.AmountPaise,
			CreditLeftPaise: p.CreditLeftPaise}}
	ids := make([]string, 0, len(p.Parties))
	for _, pp := range p.Parties {
		v := PreviewParty{PartyID: pp.PartyID, AmountPaise: pp.AmountPaise, CreditLeftPaise: pp.CreditLeftPaise, Lines: make([]PreviewLine, 0, len(pp.Lines))}
		for _, l := range pp.Lines {
			v.Lines = append(v.Lines, PreviewLine(l))
		}
		out.Parties = append(out.Parties, v)
		ids = append(ids, pp.PartyID)
	}
	if len(ids) == 0 {
		return out, nil
	}
	names, err := h.names.SupplierNames(ctx, q.TenantID, ids)
	if err != nil {
		return ImportCreditPreview{}, fmt.Errorf("purchase import_credit_preview: supplier names: %w", err)
	}
	for i := range out.Parties {
		out.Parties[i].PartyName = names[out.Parties[i].PartyID]
	}
	return out, nil
}
