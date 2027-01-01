package sources

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/amountwords"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

// DepositSlipReader reads one bank deposit slip ([query.ErrFactsNotFound]).
type DepositSlipReader interface {
	DepositSlip(ctx context.Context, tenantID tenancy.ID, id string) (query.DepositSlipFacts, error)
}

// SlipChequeRow is one cheque of a slip.
type SlipChequeRow struct {
	query.SlipChequeFacts

	On string `json:"on"`
}

// DepositSlipData is what the deposit slip page shows.
type DepositSlipData struct {
	printdoc.Sheet

	Account    query.BankAccountFacts `json:"account"`
	Cheques    []SlipChequeRow        `json:"cheques,omitzero"`
	TotalPaise int64                  `json:"total_paise"`
}

// DepositSlip loads bank deposit slips.
type DepositSlip struct {
	Slips       DepositSlipReader
	Letterheads Letterheads
}

// letterhead is the company the deposit recorded, or today's while the slip is a draft.
func (s DepositSlip) letterhead(ctx context.Context, tenantID tenancy.ID, slip query.DepositSlipFacts) (printdoc.Letterhead, error) {
	if slip.Seller != nil {
		return s.Letterheads.Snapshot(ctx, tenantID, *slip.Seller)
	}
	return s.Letterheads.Letterhead(ctx, tenantID, slip.Date)
}

// Load reads one slip.
func (s DepositSlip) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Header, error) {
	slip, err := load(ctx, q, s.Slips.DepositSlip)
	if err != nil {
		return nil, err
	}
	head, err := s.letterhead(ctx, q.TenantID, slip)
	if err != nil {
		return nil, err
	}
	words, err := amountwords.Rupees(slip.TotalPaise)
	if err != nil {
		return nil, fmt.Errorf("amount in words: %w", err)
	}
	data := &DepositSlipData{
		Sheet: printdoc.Sheet{Letterhead: head, Meta: printdoc.Meta{
			Kind: kind.DepositSlip, Title: "Bank deposit slip", Number: slip.Number,
			Date: slip.Date.Format(dateLayout),
		}, AmountInWords: words},
		Account: slip.Account, TotalPaise: slip.TotalPaise,
	}
	for _, c := range slip.Cheques {
		data.Cheques = append(data.Cheques, SlipChequeRow{SlipChequeFacts: c, On: c.Date.Format(dateLayout)})
	}
	return data, nil
}
