package host

import (
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
)

// servedHandler is what the listener serves: the traced chain, with the secrets that travel in a
// path taken out before anything, the tracer included, reads it.
func ServedHandler(traced http.Handler) http.Handler {
	return httpmw.HidePathSecret(documentsports.SharedDocumentsPath)(traced)
}
