// Package service builds the analytics application: what it needs from other modules comes in through
// [Neighbours]. The host passes the real bridges, the component tests pass fakes (ADR 0062).
package service

import (
	"context"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/analytics/adapters"
	"github.com/leadkart/leadkart-go/internal/analytics/app"
	"github.com/leadkart/leadkart-go/internal/analytics/app/command"
	"github.com/leadkart/leadkart-go/internal/analytics/app/query"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activitytarget"
	"github.com/leadkart/leadkart-go/internal/analytics/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Neighbours is what analytics reads of other modules.
type Neighbours struct {
	Team    query.TeamReader
	Members activitytarget.MemberLister
	// Offset is the company's business-day offset from UTC, in minutes.
	Offset func(ctx context.Context, tenantID tenancy.ID) (int, error)
	Now    func() time.Time
	// Sellers, Basis and SalesTargets are the sales side of a scorecard (see query.Reads).
	Sellers      func(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]bool, error)
	Basis        func(ctx context.Context, tenantID tenancy.ID) (string, error)
	SalesTargets func(ctx context.Context, tenantID tenancy.ID, scope leadscope.Scope, from, to time.Time) (map[string]query.SalesTarget, error)
}

// NewApplication wires the module over its repositories and neighbours.
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, n Neighbours) app.Application {
	facts := adapters.NewFactStore(pool, tx)
	plans := adapters.NewTargetRepository(pool, tx)
	reads := query.Reads{
		Facts: facts, Plans: plans, People: n.Members, Sellers: n.Sellers, Basis: n.Basis,
		SalesTargets: n.SalesTargets, Offset: n.Offset, Now: n.Now,
	}
	return app.Application{
		Commands: app.Commands{
			RecordFacts:        command.NewRecordFactsHandler(facts),
			SetActivityTargets: command.NewSetActivityTargetsHandler(plans, n.Members, n.Now),
		},
		Queries: app.Queries{
			GetActivityTargets: query.NewGetActivityTargetsHandler(plans, n.Members, facts, n.Offset, n.Now),
			GetScorecards:      query.NewGetScorecardsHandler(reads),
			GetMemberScorecard: query.NewGetMemberScorecardHandler(reads),
			GetLeaderboard:     query.NewGetLeaderboardHandler(reads),
			GetGrowth:          query.NewGetGrowthHandler(reads),
			LeadSourceROI:      query.NewGetLeadSourceROIHandler(reads),
			MarketplaceROI:     query.NewGetMarketplaceROIHandler(reads),
		},
		LeadTeam:    n.Team,
		BusinessDay: n.Offset,
	}
}

// NewSubscribers builds the handlers that record facts from other modules' events. Recording reads
// no other module.
func NewSubscribers(pool *pgxpool.Pool, tx *pg.Transactor) []cqrs.EventHandler {
	record := command.NewRecordFactsHandler(adapters.NewFactStore(pool, tx))
	return subscribers.Handlers(subscribers.NewFactsSubscriber(record))
}
