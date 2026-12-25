// wire_documents.go — the composition root of the documents module (ADR 0091): its object store and the
// pre-render of the sales documents at issue.

package main

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	documentsservice "github.com/leadkart/leadkart-go/internal/documents/service"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
)

// wireObjectStore builds the documents' object store. In production it also checks the bucket keeps
// what is written for the legal period (Object Lock, compliance mode), and the process does not start
// when it does not. A development run with no store configured gets one whose calls fail.
func wireObjectStore(ctx context.Context, cfg config.AppConfig) (documentsapp.ObjectStore, error) {
	if cfg.ObjectStore.Endpoint == "" {
		return objectstore.Unconfigured{}, nil
	}
	store, err := objectstore.NewS3(cfg.ObjectStore)
	if err != nil {
		return nil, err
	}
	if cfg.Env == config.EnvProduction {
		if err := store.CheckRetention(ctx, cfg.ObjectStore.RetentionYears); err != nil {
			return nil, fmt.Errorf("object store: %w", err)
		}
	}
	return store, nil
}

// wireDocuments subscribes the pre-render over the same engine the API prints with.
func wireDocuments(deps hostDeps) (moduleWiring, error) {
	app, err := workerDocuments(deps)
	if err != nil {
		return moduleWiring{}, err
	}
	return moduleWiring{handlers: documentsservice.NewEventHandlers(app, deps.Log)}, nil
}

// workerDocuments composes the documents module the worker prints with.
func workerDocuments(deps hostDeps) (documentsapp.Application, error) {
	store := deps.Files
	if store == nil {
		store = objectstore.Unconfigured{}
	}
	// The pre-render reads at all scope, so the reporting tree is only asked for by the API.
	return bridges.NewDocuments(deps.Documents, deps.Tx,
		identityadapters.NewReportingTreePG(deps.Tx, deps.Log, otel.Meter(identityadapters.ReportingTreeMeterName)), store, deps.Now)
}
