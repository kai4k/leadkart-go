// Package app groups the analytics module's use cases.
package app

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/analytics/app/command"
	"github.com/leadkart/leadkart-go/internal/analytics/app/query"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Application is the module's command and query handlers.
type Application struct {
	Commands Commands
	Queries  Queries
	// LeadTeam reads the caller's reporting tree, for the ports to resolve scope and reach.
	LeadTeam query.TeamReader
	// BusinessDay is the company's business-day offset from UTC in minutes, for export files.
	BusinessDay func(ctx context.Context, tenantID tenancy.ID) (int, error)
}

// Commands change state.
type Commands struct {
	RecordFacts        command.RecordFactsHandler
	SetActivityTargets command.SetActivityTargetsHandler
}

// Queries read state.
type Queries struct {
	GetActivityTargets query.GetActivityTargetsHandler
	GetScorecards      query.GetScorecardsHandler
	GetMemberScorecard query.GetMemberScorecardHandler
	GetLeaderboard     query.GetLeaderboardHandler
	GetGrowth          query.GetGrowthHandler
	LeadSourceROI      query.GetLeadSourceROIHandler
	MarketplaceROI     query.GetMarketplaceROIHandler
}
