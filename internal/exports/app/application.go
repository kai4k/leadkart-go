// Package app holds the exports module's use cases (ADR 0094).
package app

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/exports/app/command"
	"github.com/leadkart/leadkart-go/internal/exports/app/query"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

// Application is the exports facade.
type Application struct {
	Commands Commands
	Queries  Queries
}

// Commands aggregates the command handlers.
type Commands struct {
	RequestExport command.RequestExportHandler
}

// Queries aggregates the query handlers.
type Queries struct {
	GetExport      query.GetExportHandler
	OpenExportFile query.OpenExportFileHandler
}

// New composes the module.
func New(requests exportrequest.Repository, store query.ObjectReader, builders []Builder, now func() time.Time) Application {
	permissions := make(map[string][]string, len(builders))
	ifHeld := make(map[string][]string, len(builders))
	for _, b := range builders {
		permissions[b.Route], ifHeld[b.Route] = b.Permissions, b.IfHeld
	}
	newID := func() exportrequest.ID { return exportrequest.ID(ids.NewV7().String()) }
	return Application{
		Commands: Commands{RequestExport: command.NewRequestExportHandler(requests, newID, now)},
		Queries: Queries{
			GetExport:      query.NewGetExportHandler(requests),
			OpenExportFile: query.NewOpenExportFileHandler(requests, store, permissions, ifHeld, now),
		},
	}
}
