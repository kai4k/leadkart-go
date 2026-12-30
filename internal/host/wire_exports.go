// wire_exports.go — the composition root of the exports module (ADR 0094): its rows and its bucket.

package host

import (
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	exportsapp "github.com/leadkart/leadkart-go/internal/exports/app"
	exportsquery "github.com/leadkart/leadkart-go/internal/exports/app/query"
	exportsservice "github.com/leadkart/leadkart-go/internal/exports/service"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityapp "github.com/leadkart/leadkart-go/internal/identity/app"
	identityservice "github.com/leadkart/leadkart-go/internal/identity/service"
)

// wireStoredFiles composes the modules that keep files (ADR 0098).
func wireStoredFiles(deps Deps, builders []exportsapp.Builder) (documents, employeeDocuments, exports ServerOption) {
	store := objectstore.NewPostgres(deps.Tx)
	docs := WireDocuments(deps, store)
	return WithDocuments(docs), WithEmployeeDocuments(WireEmployeeDocuments(deps, docs)), WithExports(WireExports(deps, store, builders))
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
