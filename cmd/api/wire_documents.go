// wire_documents.go — the composition root of the documents module (ADR 0091): its object store.

package main

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/config"
	documentsadapters "github.com/leadkart/leadkart-go/internal/documents/adapters"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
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

// wireDocuments composes the documents module over store.
func wireDocuments(deps hostDeps, store documentsapp.ObjectStore) documentsapp.Application {
	return documentsapp.New(documentsadapters.NewFileRepository(deps.Tx), store, deps.Now)
}
