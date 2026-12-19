package tablehttp

import (
	"context"
	"io"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// File is a download whose bytes its module writes itself (a return file a
// government portal reads).
type File struct {
	Name, ContentType string
	Format            Format
	List              *listquery.ListSpec
	TextParams        []string
}

// SendFile answers f, written by write, under the exporter's slots, probe and
// deadline. write answers the rows it wrote, on failure too.
func SendFile(ex *Exporter, w http.ResponseWriter, r *http.Request, f File, probe Probe,
	write func(ctx context.Context, w io.Writer) (int, error), note Note,
) {
	ex.send(w, r, download{
		format: f.Format, name: f.Name, contentType: f.ContentType,
		params: AuditParams(r.URL.Query(), f.List, f.TextParams),
		write:  func(ctx context.Context, w io.Writer, _ func()) (int, error) { return write(ctx, w) },
	}, probe, note)
}
