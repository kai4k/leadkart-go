// wire_exports.go — the composition root of the modules that serve stored files: documents and exports.

package host

import (
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	exportsapp "github.com/leadkart/leadkart-go/internal/exports/app"
	exportsservice "github.com/leadkart/leadkart-go/internal/exports/service"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityapp "github.com/leadkart/leadkart-go/internal/identity/app"
	identityservice "github.com/leadkart/leadkart-go/internal/identity/service"
)

// wireStoredFiles composes the modules that serve stored files.
func wireStoredFiles(deps Deps, builders []exportsapp.Builder) (documents, employeeDocuments, exports ServerOption, err error) {
	docs, err := WireDocuments(deps)
	if err != nil {
		return nil, nil, nil, err
	}
	return WithDocuments(docs), WithEmployeeDocuments(WireEmployeeDocuments(deps, docs)), WithExports(WireExports(deps, builders)), nil
}

// WireEmployeeDocuments composes identity's member documents over the documents module's files.
func WireEmployeeDocuments(deps Deps, docs documentsapp.Application) identityapp.EmployeeDocuments {
	return identityservice.NewEmployeeDocuments(deps.Pool, deps.Tx, deps.Now,
		bridges.EmployeeFiles{Files: docs.Queries.FileInfo, Opened: docs.Queries.FileContent})
}

// WireDocuments composes the documents module.
func WireDocuments(deps Deps) (documentsapp.Application, error) {
	return bridges.NewDocuments(deps.Tx, NewProductionHierarchyReader(deps.Tx), deps.Now)
}

// WireExports composes the exports module.
func WireExports(deps Deps, builders []exportsapp.Builder) exportsapp.Application {
	return exportsservice.NewApplication(deps.Tx, builders, deps.Now)
}
