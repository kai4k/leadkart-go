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

// JobWorkChallanReader reads one job work challan ([query.ErrFactsNotFound]).
type JobWorkChallanReader interface {
	JobWorkChallan(ctx context.Context, tenantID tenancy.ID, id string) (query.JobWorkChallanFacts, error)
}

// JobWorkChallanData is what the challan page shows: the particulars of CGST Rule 55.
type JobWorkChallanData struct {
	printdoc.Sheet

	JobWorker printdoc.Party `json:"job_worker"`
	// PlaceOfSupply is the job worker's state.
	PlaceOfSupply string                   `json:"place_of_supply"`
	Purpose       string                   `json:"purpose"`
	ReturnDueOn   string                   `json:"return_due_on"`
	Lines         []query.JobWorkLineFacts `json:"lines,omitzero"`
	TotalPaise    int64                    `json:"total_paise"`
}

// JobWorkChallan loads job work challans.
type JobWorkChallan struct {
	Challans    JobWorkChallanReader
	Letterheads Letterheads
}

// Load reads one challan.
func (s JobWorkChallan) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Header, error) {
	challan, err := load(ctx, q, s.Challans.JobWorkChallan)
	if err != nil {
		return nil, err
	}
	head, err := s.Letterheads.Snapshot(ctx, q.TenantID, challan.Seller)
	if err != nil {
		return nil, err
	}
	worker := supplierParty("Job worker", challan.JobWorker)
	words, err := amountwords.Rupees(challan.TotalPaise)
	if err != nil {
		return nil, fmt.Errorf("amount in words: %w", err)
	}
	data := &JobWorkChallanData{
		Sheet: printdoc.Sheet{Letterhead: head, Meta: printdoc.Meta{
			Kind: kind.JobWorkChallan, Title: "Delivery challan for job work", Number: challan.Number,
			Date: challan.Date.Format(dateLayout),
		}, AmountInWords: words},
		JobWorker: worker, PlaceOfSupply: joinNonBlank(" ", worker.StateName, worker.StateCode),
		Purpose: challan.Purpose, ReturnDueOn: challan.ReturnDueOn.Format(dateLayout),
		Lines: challan.Lines, TotalPaise: challan.TotalPaise,
	}
	return data, nil
}
