package tablehttp

import (
	"io"
	"log/slog"
	"net/http"
)

// ContentType is the media type of a format's files.
func ContentType(format Format) string { return contentTypes[format] }

// Download answers body as a file named name.
func Download(w http.ResponseWriter, r *http.Request, name, contentType string, body io.Reader) {
	fileHeaders(w, name, contentType)
	// the status is already sent, so a failed copy can only be logged; the client sees a short body
	if _, err := io.Copy(w, body); err != nil {
		slog.WarnContext(r.Context(), "export: download", "err", err, "path", r.URL.Path)
	}
}
