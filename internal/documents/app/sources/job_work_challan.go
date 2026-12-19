package sources

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// JobWorkChallanReader reads one job work challan ([query.ErrFactsNotFound]).
type JobWorkChallanReader interface {
	JobWorkChallan(ctx context.Context, tenantID tenant.ID, id string) (query.JobWorkChallanFacts, error)
}

// JobWorkChallanData is what the challan template reads: the particulars of CGST Rule 55.
type JobWorkChallanData struct {
	printdoc.Sheet

	JobWorker printdoc.Party
	// PlaceOfSupply is the job worker's state.
	PlaceOfSupply string
	Purpose       string
	ReturnDueOn   string
	Lines         []query.JobWorkLineFacts
	TotalPaise    int64
}

// JobWorkChallan loads job work challans.
type JobWorkChallan struct {
	Challans    JobWorkChallanReader
	Letterheads Letterheads
}

// Load reads one challan.
func (s JobWorkChallan) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
	challan, err := load(ctx, q, s.Challans.JobWorkChallan)
	if err != nil {
		return nil, err
	}
	head, err := s.Letterheads.Letterhead(ctx, q.TenantID, challan.Date)
	if err != nil {
		return nil, err
	}
	worker := supplierParty("Job worker", challan.JobWorker)
	data := &JobWorkChallanData{
		Sheet: printdoc.Sheet{Letterhead: head, Meta: printdoc.Meta{
			Kind: kind.JobWorkChallan, Title: "Delivery challan for job work", Number: challan.Number,
			Date: challan.Date.Format(dateLayout), SourceVersion: challan.Version,
		}},
		JobWorker: worker, PlaceOfSupply: joinNonBlank(" ", worker.StateName, worker.StateCode),
		Purpose: challan.Purpose, ReturnDueOn: challan.ReturnDueOn.Format(dateLayout),
		Lines: challan.Lines, TotalPaise: challan.TotalPaise,
	}
	return document{meta: data.Meta, data: data}, nil
}
