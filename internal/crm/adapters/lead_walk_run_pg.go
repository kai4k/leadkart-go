package adapters

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// leadWalker is one walk statement as the reader runs it: alone, or in a batch of several (one round trip, one connection: the snapshot's), and the
// filters its own seek serves. The table of them is lead_walk_table_pg.go; the filters each serves are generated (lead_walks_gen.go).
type leadWalker struct {
	run    func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error)
	batch  func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error)
	served []string
}

// stepKey is the place of a step in the sort: the columns every sort orders by, in the shape of a lead row (so the sorts' own order and cursor serve).
func stepKey(s leadStep) db.CrmCrmLead {
	return db.CrmCrmLead{
		ID: s.ID, CreatedAt: s.CreatedAt, LastContactedAt: s.LastContactedAt, NextFollowUpAt: s.NextFollowUpAt,
		ContactNameKey: s.ContactNameKey, TemperatureRank: s.TemperatureRank,
	}
}

func convertSteps[R any](rows []R, to func(R) leadStep) []leadStep {
	out := make([]leadStep, len(rows))
	for i, r := range rows {
		out[i] = to(r)
	}
	return out
}

func mapArgs[P any](as []leadListArgs, f func(leadListArgs) P) []P {
	out := make([]P, len(as))
	for i, a := range as {
		out[i] = f(a)
	}
	return out
}

// collectSteps reads the answers of a pgx batch: each statement's rows as steps, the first error the batch's. The batch is closed once it has been read.
func collectSteps[R any](n int, query func(func(int, []R, error)), closeBatch func() error, to func(R) leadStep) ([][]leadStep, error) {
	out := make([][]leadStep, n)
	var first error
	query(func(i int, rows []R, err error) {
		if err != nil && first == nil {
			first = err
		}
		out[i] = convertSteps(rows, to)
	})
	if err := closeBatch(); err != nil && first == nil {
		first = err
	}
	return out, first
}
