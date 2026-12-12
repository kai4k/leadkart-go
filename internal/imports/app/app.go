// Package app holds the imports module Application facade (TDL Wild Workouts layout): the chunk
// subscribers (cmd/worker) call ApplyChunk and RecordChunk, the HTTP ports call Queries, and the bulkimport.Ledger bridge (cmd/internal/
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
	LandRows command.LandRowsHandler
	// DismissRow dismisses an Import inbox row (ADR 0081).
	DismissRow command.DismissRowHandler
	// EditRow edits an open Import inbox row's payload (design 2026-12-12 §4.2.3); the row's owning module retries it.
	EditRow command.EditRowHandler
	// RetryRow retries an Import inbox row through its kind's handler (X3 deletes it; no route serves it any more): wired (cmd/api) once every per-row
	// kind's module is built.
	RetryRow *command.RetryRowHandler
}

// Queries aggregates the imports query handlers.
type Queries struct {
	ListImports query.ListImportsHandler
	GetImport   query.GetImportHandler
	KnownKeys   query.KnownKeysHandler
	ListInbox   query.ListInboxHandler
	GetInboxRow query.GetInboxRowHandler
	// GetHeldRow is the query port the kinds' retry routes read a held row through.
	GetHeldRow query.GetHeldRowHandler
}
