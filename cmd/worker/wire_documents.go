// wire_documents.go — the composition root of the documents module in the worker: the pre-render of the
// sales documents at issue.

package main

import (
	"go.opentelemetry.io/otel"

	documentsservice "github.com/leadkart/leadkart-go/internal/documents/service"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
)

// wireDocuments subscribes the pre-render over the same builder the API prints with.
func wireDocuments(deps hostDeps) (moduleWiring, error) {
	// The pre-render reads at all scope, so the reporting tree is only asked for by the API.
	app, err := bridges.NewDocuments(deps.Tx,
		identityadapters.NewReportingTreePG(deps.Tx, deps.Log, otel.Meter(identityadapters.ReportingTreeMeterName)), deps.Now)
	if err != nil {
		return moduleWiring{}, err
	}
	return moduleWiring{handlers: documentsservice.NewEventHandlers(app, deps.Log)}, nil
}
