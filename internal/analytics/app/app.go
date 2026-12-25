// Package app groups the analytics module's use cases.
package app

import (
	"github.com/leadkart/leadkart-go/internal/analytics/app/command"
	"github.com/leadkart/leadkart-go/internal/analytics/app/query"
)

// Application is the module's command and query handlers.
type Application struct {
	Commands Commands
	Queries  Queries
	// LeadTeam reads the caller's reporting tree, for the ports to resolve scope and reach.
	LeadTeam query.TeamReader
}

// Commands change state.
type Commands struct {
	RecordFacts        command.RecordFactsHandler
	SetActivityTargets command.SetActivityTargetsHandler
}

// Queries read state.
type Queries struct {
	GetActivityTargets query.GetActivityTargetsHandler
}
