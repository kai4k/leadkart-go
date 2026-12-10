// Package app holds the imports module Application facade (TDL Wild Workouts layout): the subscriber
// calls RecordChunk, the HTTP ports call Queries, and the bulkimport.Ledger bridge (cmd/internal/
// bridges) calls LandRows and KnownKeys inside each per-row chunk's transaction.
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
	LandRows    command.LandRowsHandler
	// DismissRow dismisses an Import inbox row (ADR 0081).
	DismissRow command.DismissRowHandler
	// RetryRow retries an Import inbox row through its kind's handler: wired (cmd/api) once every per-row
	// kind's module is built; its route is served only then.
	RetryRow *command.RetryRowHandler
}

// Queries aggregates the imports query handlers.
type Queries struct {
	ListImports query.ListImportsHandler
	GetImport   query.GetImportHandler
	KnownKeys   query.KnownKeysHandler
	ListInbox   query.ListInboxHandler
	GetInboxRow query.GetInboxRowHandler
}
