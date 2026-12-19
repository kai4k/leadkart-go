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
	// Fail answers an error of the loader; nil is a 500.
	Fail func(w http.ResponseWriter, r *http.Request, err error)
}

// SendFile answers f under the exporter's slots and deadline. load reads the
// file's data, no more than limit rows, and answers how many it holds; a file
// over the format's cap is refused. write writes what load read and answers the
// rows it wrote, on failure too.
func SendFile[T any](ex *Exporter, w http.ResponseWriter, r *http.Request, f File, // arch-test:bare-any-generic — T is the module's own data; it is only handed from load to write.
	load func(ctx context.Context, limit int) (T, int, error),
	write func(ctx context.Context, w io.Writer, data T) (int, error), note Note,
) {
	ex.send(w, r, download{
		format: f.Format, name: f.Name, contentType: f.ContentType, fail: f.Fail,
		params: AuditParams(r.URL.Query(), f.List, f.TextParams),
		prepare: func(ctx context.Context) (writeFunc, *Refusal, error) {
			data, rows, err := load(ctx, maxRows(f.Format)+1)
			if err != nil {
				return nil, nil, err
			}
			if rows > maxRows(f.Format) {
				return nil, tooLarge(f.Format, "download CSV or narrow the filters"), nil
			}
			return func(ctx context.Context, w io.Writer, flush func() error) (int, error) {
				n, err := write(ctx, w, data)
				if err != nil {
					return n, err
				}
				return n, flush()
			}, nil, nil
		},
	}, note)
}
