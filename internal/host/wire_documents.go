// wire_documents.go — the composition root of the documents module (ADR 0091): its object store.

package host

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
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

// wireAPIDocuments composes the module over the configured object store.
func wireAPIDocuments(ctx context.Context, cfg config.AppConfig, deps Deps) (documentsapp.Application, error) {
	store, err := wireObjectStore(ctx, cfg)
	if err != nil {
		return documentsapp.Application{}, err
	}
	return WireDocuments(cfg.Documents, deps, store)
}

// WireDocuments composes the documents module over store.
func WireDocuments(cfg config.DocumentsConfig, deps Deps, store documentsapp.ObjectStore) (documentsapp.Application, error) {
	return bridges.NewDocuments(cfg, deps.Tx, NewProductionHierarchyReader(deps.Tx), store, deps.Now)
}
