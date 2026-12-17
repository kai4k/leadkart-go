package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
)

// ImportLeadFilter is the caller's lead filter for an import's credits: restricted false = every customer of the
// import; otherwise the ids of the customers in the scope (the write and the preview of one caller cover the same).
func ImportLeadFilter(ctx context.Context, scope leadscope.Scope, leads LeadSource, tid tenant.ID) (ids []string, restricted bool, err error) {
	return leadIDsInScope(ctx, scope, leads, tenancy.ID(tid))
}

// ImportCreditPreviewQuery is the input of GET /orders/imports/{importId}/credit-application-proposals. LeadIDs and
// RestrictLeads are the caller's lead scope ([ImportLeadFilter]): a customer outside it is neither proposed nor read
// into the fingerprint.
type ImportCreditPreviewQuery struct {
	TenantID      tenant.ID
	ImportID      string
	LeadIDs       []string
	RestrictLeads bool
}

// PreviewTotals are the totals of a preview (apply credit 3).
type PreviewTotals struct {
	Parties         int
	Credits         int
	BillsSettled    int
	AmountPaise     int64
	CreditLeftPaise int64
}

// PreviewLine is one line of a customer's proposal.
type PreviewLine struct {
	SourceID, SourceNumber string
	TargetID, TargetNumber string
	TargetDueOn            time.Time
	AmountPaise            int64
}

// PreviewParty is a customer with at least one line.
type PreviewParty struct {
	PartyID         string
	PartyName       string
	AmountPaise     int64
	CreditLeftPaise int64
	Lines           []PreviewLine
}

// ImportCreditPreview is the answer: the fingerprint of the state read, the totals and the customers with a line.
type ImportCreditPreview struct {
	Fingerprint string
	Totals      PreviewTotals
	Parties     []PreviewParty
}

// ImportCreditPreviewHandler proposes an import's credits applied oldest first for every customer, from one unlocked
// read of the import's openings (the confirm re-reads each customer under its money lock).
type ImportCreditPreviewHandler struct {
	today     BusinessDay
	imports   creditapplication.ImportReader
	customers customerNames
}

// NewImportCreditPreviewHandler wires the handler; WithCustomers names the customers.
func NewImportCreditPreviewHandler(imports creditapplication.ImportReader, today BusinessDay, opts ...Option) ImportCreditPreviewHandler {
	if imports == nil || today == nil {
		panic("query: NewImportCreditPreviewHandler needs the import reader and the business day")
	}
	return ImportCreditPreviewHandler{imports: imports, today: today, customers: customerNames{newSettings(opts).customers}}
}

// Handle answers the preview; [settlement.ErrImportNotFound] when the company has no opening of the import.
func (h ImportCreditPreviewHandler) Handle(ctx context.Context, q ImportCreditPreviewQuery) (ImportCreditPreview, error) {
	if q.TenantID.IsZero() || q.ImportID == "" {
		return ImportCreditPreview{}, errors.New("orders import_credit_preview: tenant and import id required")
	}
	docs, err := h.imports.ImportDocuments(ctx, q.TenantID, q.ImportID)
	if err != nil {
		return ImportCreditPreview{}, fmt.Errorf("orders import_credit_preview: %w", err)
	}
	if q.RestrictLeads {
		docs = settlement.InParties(docs, q.LeadIDs)
	}
	today, err := h.today(ctx, q.TenantID)
	if err != nil {
		return ImportCreditPreview{}, fmt.Errorf("orders import_credit_preview: the business day: %w", err)
	}
	p, err := settlement.ProposeImport(docs, today)
	if err != nil {
		return ImportCreditPreview{}, fmt.Errorf("orders import_credit_preview: %w", err)
	}
	out := ImportCreditPreview{Fingerprint: p.Fingerprint, Parties: make([]PreviewParty, 0, len(p.Parties)),
		Totals: PreviewTotals{Parties: len(p.Parties), Credits: p.Credits, BillsSettled: p.BillsSettled, AmountPaise: p.AmountPaise,
			CreditLeftPaise: p.CreditLeftPaise}}
	for _, pp := range p.Parties {
		v := PreviewParty{PartyID: pp.PartyID, AmountPaise: pp.AmountPaise, CreditLeftPaise: pp.CreditLeftPaise, Lines: make([]PreviewLine, 0, len(pp.Lines))}
		for _, l := range pp.Lines {
			v.Lines = append(v.Lines, PreviewLine(l))
		}
		out.Parties = append(out.Parties, v)
	}
	if err := fill(ctx, h.customers, q.TenantID, out.Parties,
		func(v *PreviewParty) string { return v.PartyID },
		func(v *PreviewParty, k leadcontact.Contact) { v.PartyName = k.Name }); err != nil {
		return ImportCreditPreview{}, fmt.Errorf("orders import_credit_preview: %w", err)
	}
	return out, nil
}

// BusinessDay is the company's business day: documents dated after it are left out of a proposal (they can never be
// applied), exactly as the confirm leaves them out.
type BusinessDay func(ctx context.Context, tenantID tenant.ID) (time.Time, error)
