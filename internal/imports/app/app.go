// Package app holds the imports module Application facade (TDL Wild Workouts layout): the subscriber
// calls Commands, the HTTP ports call Queries.
package app

import (
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
)

// Application is the imports facade.
type Application struct {
	Commands Commands
	Queries  Queries
}

// Commands aggregates the imports command handlers.
type Commands struct {
	RecordChunk command.RecordChunkHandler
}

// Queries aggregates the imports query handlers.
type Queries struct {
	ListImports query.ListImportsHandler
	GetImport   query.GetImportHandler
}
