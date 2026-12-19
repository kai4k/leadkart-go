// wire_documents.go — the composition root of the documents module (ADR 0091): its object store.

package main

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/config"
	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	documentsadapters "github.com/leadkart/leadkart-go/internal/documents/adapters"
	documentsrender "github.com/leadkart/leadkart-go/internal/documents/adapters/render"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

// wireObjectStore builds the documents' object store. In production it also checks the bucket keeps
// what is written for the legal period (Object Lock, compliance mode), and the process does not start
// when it does not. A development run with no store configured gets one whose calls fail.
func wireObjectStore(ctx context.Context, cfg config.AppConfig) (documentsapp.ObjectStore, error) {
	if cfg.ObjectStore.Endpoint == "" {
		return documentsadapters.UnconfiguredObjectStore{}, nil
	}
	store, err := documentsadapters.NewS3ObjectStore(cfg.ObjectStore)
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

// wireAPIDocuments composes the module over the configured object store.
func wireAPIDocuments(ctx context.Context, cfg config.AppConfig, deps hostDeps) (documentsapp.Application, error) {
	store, err := wireObjectStore(ctx, cfg)
	if err != nil {
		return documentsapp.Application{}, err
	}
	return wireDocuments(cfg.Documents, deps, store)
}

// wireDocuments composes the documents module over store. No kind has a loader yet, so nothing is
// printed with the company's copy labels yet.
func wireDocuments(cfg config.DocumentsConfig, deps hostDeps, store documentsapp.ObjectStore) (documentsapp.Application, error) {
	kit, err := documentsrender.New()
	if err != nil {
		return documentsapp.Application{}, fmt.Errorf("document templates: %w", err)
	}
	var renderer documentsapp.PDFRenderer = documentsadapters.UnconfiguredRenderer{}
	if cfg.GotenbergURL != "" {
		renderer = documentsadapters.NewGotenberg(cfg.GotenbergURL, cfg.RenderTimeout, documentsadapters.NewRendererClient())
	}
	return documentsapp.New(documentsapp.Deps{
		Files:      documentsadapters.NewFileRepository(deps.Tx),
		Renditions: documentsadapters.NewRenditionRepository(deps.Tx),
		ShareLinks: documentsadapters.NewShareLinkRepository(deps.Tx),
		Names:      bridges.NewMemberNames(deps.Tx),
		Store:      store,
		Renderer:   renderer,
		Pages:      kit,
		Kinds:      kind.Registered(),
		Loaders:    printdoc.Loaders{},
		Labels: bridges.CopyLabels{Labels: companysettingsquery.NewCopyLabelsHandler(
			companysettingsadapters.NewDocumentSettingsRepository(deps.Pool, deps.Tx))},
		LeadTeam: newProductionHierarchyReader(deps.Tx),
		Now:      deps.Now,
		Meter:    otel.GetMeterProvider().Meter("leadkart/api"),
	}), nil
}
