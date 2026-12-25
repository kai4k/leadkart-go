// wire_exports.go — the composition root of the exports module (ADR 0094): its rows and its bucket.

package host

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	exportsapp "github.com/leadkart/leadkart-go/internal/exports/app"
	exportsquery "github.com/leadkart/leadkart-go/internal/exports/app/query"
	exportsservice "github.com/leadkart/leadkart-go/internal/exports/service"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityapp "github.com/leadkart/leadkart-go/internal/identity/app"
	identityservice "github.com/leadkart/leadkart-go/internal/identity/service"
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
func wireStoredFiles(ctx context.Context, cfg config.AppConfig, deps Deps, builders []exportsapp.Builder) (documents, employeeDocuments, exports ServerOption, err error) {
	docs, err := wireAPIDocuments(ctx, cfg, deps)
	if err != nil {
		return nil, nil, nil, err
	}
	store, err := wireExportStore(cfg.ObjectStore)
	if err != nil {
		return nil, nil, nil, err
	}
	return WithDocuments(docs), WithEmployeeDocuments(WireEmployeeDocuments(deps, docs)), WithExports(WireExports(deps, store, builders)), nil
}

// WireEmployeeDocuments composes identity's member documents over the documents module's files.
func WireEmployeeDocuments(deps Deps, docs documentsapp.Application) identityapp.EmployeeDocuments {
	return identityservice.NewEmployeeDocuments(deps.Pool, deps.Tx, deps.Now,
		bridges.EmployeeFiles{Files: docs.Queries.FileInfo, Opened: docs.Queries.FileContent})
}

// WireExports composes the exports module over store.
func WireExports(deps Deps, store exportsquery.ObjectReader, builders []exportsapp.Builder) exportsapp.Application {
	return exportsservice.NewApplication(deps.Tx, store, builders, deps.Now)
}
