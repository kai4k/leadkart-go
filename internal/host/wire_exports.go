// wire_exports.go — the composition root of the exports module (ADR 0094): its rows and its bucket.

package host

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	exportsadapters "github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsapp "github.com/leadkart/leadkart-go/internal/exports/app"
	exportsquery "github.com/leadkart/leadkart-go/internal/exports/app/query"
)

// wireExportStore is the object store over the exports bucket. A development run with no store
// configured gets one whose calls fail.
func wireExportStore(cfg config.ObjectStoreConfig) (exportsquery.ObjectReader, error) {
	if cfg.Endpoint == "" {
		return objectstore.Unconfigured{}, nil
	}
	cfg.Bucket = cfg.ExportsBucket
	return objectstore.NewS3(cfg)
}

// wireStoredFiles composes the two modules that keep files in the object store. ADR 0091: production
// does not start on a bucket that would not keep the documents.
func wireStoredFiles(ctx context.Context, cfg config.AppConfig, deps Deps, builders []exportsapp.Builder) (documents, exports ServerOption, err error) {
	docs, err := wireAPIDocuments(ctx, cfg, deps)
	if err != nil {
		return nil, nil, err
	}
	store, err := wireExportStore(cfg.ObjectStore)
	if err != nil {
		return nil, nil, err
	}
	return WithDocuments(docs), WithExports(WireExports(deps, store, builders)), nil
}

// WireExports composes the exports module over store. No module has a builder yet.
func WireExports(deps Deps, store exportsquery.ObjectReader, builders []exportsapp.Builder) exportsapp.Application {
	return exportsapp.New(exportsadapters.NewExportRequestRepository(deps.Tx), store, builders, deps.Now)
}
