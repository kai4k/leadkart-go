// wire_documents.go — the composition root of the documents module (ADR 0091): its file store.

package host

import (
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
)

// WireDocuments composes the documents module over store.
func WireDocuments(deps Deps, store documentsapp.ObjectStore) documentsapp.Application {
	return bridges.NewDocuments(deps.Tx, NewProductionHierarchyReader(deps.Tx), store, deps.Now)
}
