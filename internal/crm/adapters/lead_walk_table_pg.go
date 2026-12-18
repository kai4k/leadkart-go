package adapters

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// leadWalkers are the walk statements by name: each one's single and batched run, and the filters its own seek serves (leadServed, generated with the
// statements). One entry per statement of crm_lead_lists.sql: the sort and filter tests walk every one.
var leadWalkers = map[string]leadWalker{
	"WalkCrmLeadsByCreatedDesc": {
		run: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error) {
			rows, err := q.WalkCrmLeadsByCreatedDesc(ctx, a.forWalkCrmLeadsByCreatedDesc())
			return convertSteps(rows, func(r db.WalkCrmLeadsByCreatedDescRow) leadStep { return leadStep(r) }), err
		},
		batch: func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error) {
			b := q.WalkCrmLeadsByCreatedDescBatch(ctx, mapArgs(as, leadListArgs.forWalkCrmLeadsByCreatedDescBatch))
			return collectSteps(len(as), b.Query, b.Close, func(r db.WalkCrmLeadsByCreatedDescBatchRow) leadStep { return leadStep(r) })
		},
		served: leadServed["WalkCrmLeadsByCreatedDesc"],
	},
	"WalkCrmLeadsByCreatedAsc": {
		run: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error) {
			rows, err := q.WalkCrmLeadsByCreatedAsc(ctx, a.forWalkCrmLeadsByCreatedAsc())
			return convertSteps(rows, func(r db.WalkCrmLeadsByCreatedAscRow) leadStep { return leadStep(r) }), err
		},
		batch: func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error) {
			b := q.WalkCrmLeadsByCreatedAscBatch(ctx, mapArgs(as, leadListArgs.forWalkCrmLeadsByCreatedAscBatch))
			return collectSteps(len(as), b.Query, b.Close, func(r db.WalkCrmLeadsByCreatedAscBatchRow) leadStep { return leadStep(r) })
		},
		served: leadServed["WalkCrmLeadsByCreatedAsc"],
	},
	"WalkCrmLeadsByLastContactedDesc": {
		run: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error) {
			rows, err := q.WalkCrmLeadsByLastContactedDesc(ctx, a.forWalkCrmLeadsByLastContactedDesc())
			return convertSteps(rows, func(r db.WalkCrmLeadsByLastContactedDescRow) leadStep { return leadStep(r) }), err
		},
		batch: func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error) {
			b := q.WalkCrmLeadsByLastContactedDescBatch(ctx, mapArgs(as, leadListArgs.forWalkCrmLeadsByLastContactedDescBatch))
			return collectSteps(len(as), b.Query, b.Close, func(r db.WalkCrmLeadsByLastContactedDescBatchRow) leadStep { return leadStep(r) })
		},
		served: leadServed["WalkCrmLeadsByLastContactedDesc"],
	},
	"WalkCrmLeadsByLastContactedNullsDesc": {
		run: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error) {
			rows, err := q.WalkCrmLeadsByLastContactedNullsDesc(ctx, a.forWalkCrmLeadsByLastContactedNullsDesc())
			return convertSteps(rows, func(r db.WalkCrmLeadsByLastContactedNullsDescRow) leadStep { return leadStep(r) }), err
		},
		batch: func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error) {
			b := q.WalkCrmLeadsByLastContactedNullsDescBatch(ctx, mapArgs(as, leadListArgs.forWalkCrmLeadsByLastContactedNullsDescBatch))
			return collectSteps(len(as), b.Query, b.Close, func(r db.WalkCrmLeadsByLastContactedNullsDescBatchRow) leadStep { return leadStep(r) })
		},
		served: leadServed["WalkCrmLeadsByLastContactedNullsDesc"],
	},
	"WalkCrmLeadsByLastContactedAsc": {
		run: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error) {
			rows, err := q.WalkCrmLeadsByLastContactedAsc(ctx, a.forWalkCrmLeadsByLastContactedAsc())
			return convertSteps(rows, func(r db.WalkCrmLeadsByLastContactedAscRow) leadStep { return leadStep(r) }), err
		},
		batch: func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error) {
			b := q.WalkCrmLeadsByLastContactedAscBatch(ctx, mapArgs(as, leadListArgs.forWalkCrmLeadsByLastContactedAscBatch))
			return collectSteps(len(as), b.Query, b.Close, func(r db.WalkCrmLeadsByLastContactedAscBatchRow) leadStep { return leadStep(r) })
		},
		served: leadServed["WalkCrmLeadsByLastContactedAsc"],
	},
	"WalkCrmLeadsByLastContactedNullsAsc": {
		run: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error) {
			rows, err := q.WalkCrmLeadsByLastContactedNullsAsc(ctx, a.forWalkCrmLeadsByLastContactedNullsAsc())
			return convertSteps(rows, func(r db.WalkCrmLeadsByLastContactedNullsAscRow) leadStep { return leadStep(r) }), err
		},
		batch: func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error) {
			b := q.WalkCrmLeadsByLastContactedNullsAscBatch(ctx, mapArgs(as, leadListArgs.forWalkCrmLeadsByLastContactedNullsAscBatch))
			return collectSteps(len(as), b.Query, b.Close, func(r db.WalkCrmLeadsByLastContactedNullsAscBatchRow) leadStep { return leadStep(r) })
		},
		served: leadServed["WalkCrmLeadsByLastContactedNullsAsc"],
	},
	"WalkCrmLeadsByNextFollowUpAsc": {
		run: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error) {
			rows, err := q.WalkCrmLeadsByNextFollowUpAsc(ctx, a.forWalkCrmLeadsByNextFollowUpAsc())
			return convertSteps(rows, func(r db.WalkCrmLeadsByNextFollowUpAscRow) leadStep { return leadStep(r) }), err
		},
		batch: func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error) {
			b := q.WalkCrmLeadsByNextFollowUpAscBatch(ctx, mapArgs(as, leadListArgs.forWalkCrmLeadsByNextFollowUpAscBatch))
			return collectSteps(len(as), b.Query, b.Close, func(r db.WalkCrmLeadsByNextFollowUpAscBatchRow) leadStep { return leadStep(r) })
		},
		served: leadServed["WalkCrmLeadsByNextFollowUpAsc"],
	},
	"WalkCrmLeadsByNextFollowUpNullsAsc": {
		run: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error) {
			rows, err := q.WalkCrmLeadsByNextFollowUpNullsAsc(ctx, a.forWalkCrmLeadsByNextFollowUpNullsAsc())
			return convertSteps(rows, func(r db.WalkCrmLeadsByNextFollowUpNullsAscRow) leadStep { return leadStep(r) }), err
		},
		batch: func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error) {
			b := q.WalkCrmLeadsByNextFollowUpNullsAscBatch(ctx, mapArgs(as, leadListArgs.forWalkCrmLeadsByNextFollowUpNullsAscBatch))
			return collectSteps(len(as), b.Query, b.Close, func(r db.WalkCrmLeadsByNextFollowUpNullsAscBatchRow) leadStep { return leadStep(r) })
		},
		served: leadServed["WalkCrmLeadsByNextFollowUpNullsAsc"],
	},
	"WalkCrmLeadsByNameAsc": {
		run: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error) {
			rows, err := q.WalkCrmLeadsByNameAsc(ctx, a.forWalkCrmLeadsByNameAsc())
			return convertSteps(rows, func(r db.WalkCrmLeadsByNameAscRow) leadStep { return leadStep(r) }), err
		},
		batch: func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error) {
			b := q.WalkCrmLeadsByNameAscBatch(ctx, mapArgs(as, leadListArgs.forWalkCrmLeadsByNameAscBatch))
			return collectSteps(len(as), b.Query, b.Close, func(r db.WalkCrmLeadsByNameAscBatchRow) leadStep { return leadStep(r) })
		},
		served: leadServed["WalkCrmLeadsByNameAsc"],
	},
	"WalkCrmLeadsByNameDesc": {
		run: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error) {
			rows, err := q.WalkCrmLeadsByNameDesc(ctx, a.forWalkCrmLeadsByNameDesc())
			return convertSteps(rows, func(r db.WalkCrmLeadsByNameDescRow) leadStep { return leadStep(r) }), err
		},
		batch: func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error) {
			b := q.WalkCrmLeadsByNameDescBatch(ctx, mapArgs(as, leadListArgs.forWalkCrmLeadsByNameDescBatch))
			return collectSteps(len(as), b.Query, b.Close, func(r db.WalkCrmLeadsByNameDescBatchRow) leadStep { return leadStep(r) })
		},
		served: leadServed["WalkCrmLeadsByNameDesc"],
	},
	"WalkCrmLeadsByTemperatureDesc": {
		run: func(ctx context.Context, q *db.Queries, a leadListArgs) ([]leadStep, error) {
			rows, err := q.WalkCrmLeadsByTemperatureDesc(ctx, a.forWalkCrmLeadsByTemperatureDesc())
			return convertSteps(rows, func(r db.WalkCrmLeadsByTemperatureDescRow) leadStep { return leadStep(r) }), err
		},
		batch: func(ctx context.Context, q *db.Queries, as []leadListArgs) ([][]leadStep, error) {
			b := q.WalkCrmLeadsByTemperatureDescBatch(ctx, mapArgs(as, leadListArgs.forWalkCrmLeadsByTemperatureDescBatch))
			return collectSteps(len(as), b.Query, b.Close, func(r db.WalkCrmLeadsByTemperatureDescBatchRow) leadStep { return leadStep(r) })
		},
		served: leadServed["WalkCrmLeadsByTemperatureDesc"],
	},
}
