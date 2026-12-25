package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
)

// SharedDocumentsPath precedes the token of the public read. The token opens the page, so the host
// takes what follows this path out of logs and traces ([httpmw.HidePathSecret]).
const SharedDocumentsPath = "/api/v1/shared-documents/"

// SharedDocumentHandler serves the page a share token opens to a caller who has nothing but the
// token, for the pattern "GET /api/v1/shared-documents/{shareTokenId}". Every token that opens nothing
// gets the same 404.
func SharedDocumentHandler(log *slog.Logger, a app.Application, now func() time.Time) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "private, no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex")
		view, err := a.Queries.SharedDocument.Handle(r.Context(), query.SharedDocumentQuery{
			Token: httpmw.PathSecret(r, "shareTokenId"), Now: now(),
		})
		if errors.Is(err, query.ErrSharedDocumentNotFound) {
			if errors.Is(err, file.ErrNotFound) || errors.Is(err, rendition.ErrNotFound) {
				// A link that works points at a file that is not there; the error names the link.
				log.WarnContext(r.Context(), "shared document file missing", "error", err)
			}
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeSharedDocumentNotFound, "")
			return
		}
		if err != nil {
			log.ErrorContext(r.Context(), "shared document failed", "error", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		writePage(w, r, log, view.HTML)
	})
}
