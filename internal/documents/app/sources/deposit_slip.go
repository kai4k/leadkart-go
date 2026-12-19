package sources

import (
	"context"
	"strconv"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// DepositSlipReader reads one bank deposit slip ([query.ErrFactsNotFound]).
type DepositSlipReader interface {
	DepositSlip(ctx context.Context, tenantID tenant.ID, id string) (query.DepositSlipFacts, error)
}

// DepositSlipData is what the deposit slip template reads.
type DepositSlipData struct {
	printdoc.Sheet

	Account    query.BankAccountFacts
	Cheques    []query.SlipChequeFacts
	TotalPaise int64
}

// DepositSlip loads bank deposit slips.
type DepositSlip struct {
	Slips       DepositSlipReader
	Letterheads Letterheads
}

// Load reads one slip.
func (s DepositSlip) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
	slip, err := load(ctx, q, s.Slips.DepositSlip)
	if err != nil {
		return nil, err
	}
	head, err := s.Letterheads.Letterhead(ctx, q.TenantID, slip.Date)
	if err != nil {
		return nil, err
	}
	data := &DepositSlipData{
		Sheet: printdoc.Sheet{Letterhead: head, Meta: printdoc.Meta{
			Kind: kind.DepositSlip, Title: "Bank deposit slip", Number: slip.Number,
			Date: slip.Date.Format(dateLayout),
			// The archive keys a version in 32 bits, so the time of the last change goes with the parameters.
			ParamsKey: "changed=" + strconv.FormatInt(slip.ChangedAt.UnixMicro(), 10),
		}},
		Account: slip.Account, Cheques: slip.Cheques, TotalPaise: slip.TotalPaise,
	}
	return document{meta: data.Meta, data: data}, nil
}
