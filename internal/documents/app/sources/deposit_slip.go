package sources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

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
	params, err := slipContentKey(slip)
	if err != nil {
		return nil, err
	}
	data := &DepositSlipData{
		Sheet: printdoc.Sheet{Letterhead: head, Meta: printdoc.Meta{
			Kind: kind.DepositSlip, Title: "Bank deposit slip", Number: slip.Number,
			Date: slip.Date.Format(dateLayout),
			// A slip has no version number, so what it prints goes with the parameters.
			ParamsKey: params,
		}},
		Account: slip.Account, Cheques: slip.Cheques, TotalPaise: slip.TotalPaise,
	}
	return document{meta: data.Meta, data: data}, nil
}

// slipContentKey tells one printing of a slip from another by what it shows, not by when it changed:
// two changes may carry one time, and a clock may step back.
func slipContentKey(slip query.DepositSlipFacts) (string, error) {
	shown, err := json.Marshal(struct {
		Date    time.Time
		Cheques []query.SlipChequeFacts
		Total   int64
	}{slip.Date, slip.Cheques, slip.TotalPaise})
	if err != nil {
		return "", fmt.Errorf("deposit slip content: %w", err)
	}
	sum := sha256.Sum256(shown)
	return "sum=" + hex.EncodeToString(sum[:16]), nil
}
