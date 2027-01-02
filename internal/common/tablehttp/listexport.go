// listexport.go — a list's file: the list's own request and query handler, read page by page. The
// module hands in closures, so this package knows neither its application nor its caller.

package tablehttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// ListExport is one list's export. Q is what the list's parser makes of a request.
type ListExport[T, Q any] struct { // arch-test:bare-any-generic — T is a list's row view and Q its query; neither is inspected.
	// Route, Name and Permissions are the [Builder]'s; Stem starts the file name.
	Route, Name, Stem string
	Permissions       []string
	// IfHeld is [Builder.IfHeld].
	IfHeld []string
	// Spec and TextParams say what the audit keeps of the query.
	Spec       *listquery.ListSpec
	TextParams []string
	// Totals closes the XLSX sheet with a Total row.
	Totals bool
	// Note records each ask, refusals too.
	Note Note
	// Request is the list's own parser; it writes the problem itself when it refuses.
	Request func(http.ResponseWriter, *http.Request) (Q, bool)
	// Count reads at most limit rows of the list; it refuses an over-cap list before a request is stored. nil counts
	// by walking the list's own pages.
	Count func(ctx context.Context, q Q, limit int) (int, error)
	// Refusal maps an error of Count to the [*Refusal] the list answers; nil keeps the error.
	Refusal func(error) error
	// Page reads one page; next is empty on the last one.
	Page func(ctx context.Context, q Q) (items []T, next string, err error)
	// Offset is the company's clock in the build job, for dates and the file name.
	Offset  func(context.Context) (int, error)
	Columns func(offsetMinutes int) []Column[T]
}

// Handler records an ask; a list the file could not hold, or a filter the list refuses, is refused now.
func (x ListExport[T, Q]) Handler(ex *Exporter, requests Requester) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list, ok := x.Request(w, r)
		if !ok {
			x.Note(r.Context(), Outcome{Format: FormatCSV, Params: AuditParams(r.URL.Query(), x.Spec, x.TextParams), Refused: true})
			return
		}
		ex.Accept(w, r, requests, AcceptSpec{
			Route: x.Route, Name: x.Name, Formats: []Format{FormatCSV, FormatXLSX},
			List: x.Spec, TextParams: x.TextParams, Note: x.Note,
			Probe: func(ctx context.Context, limit int) (int, error) {
				var n int
				var err error
				if x.Count != nil {
					n, err = x.Count(ctx, list, limit)
				} else {
					err = x.walk(r.URL.Query())(ctx, func(T) bool { n++; return n < limit })
				}
				if err != nil && x.Refusal != nil {
					err = x.Refusal(err)
				}
				return n, err
			},
		})
	})
}

// Builder writes the file of a stored ask, for the export job and the download.
func (x ListExport[T, Q]) Builder(ex *Exporter) Builder {
	return Builder{
		Name: x.Name, Route: x.Route, Permissions: x.Permissions, IfHeld: x.IfHeld,
		Build: func(ctx context.Context, format Format, q url.Values, w io.Writer) (Built, error) {
			offset, err := x.Offset(ctx)
			if err != nil {
				return Built{}, fmt.Errorf("%s export: %w", x.Stem, err)
			}
			rows, err := WriteList(ctx, w, format, Export[T]{
				Stem: x.Stem, Sheet: x.Name, List: x.Spec, Columns: x.Columns(offset), TextParams: x.TextParams, Totals: x.Totals,
			}, x.walk(q))
			if err != nil {
				return Built{}, fmt.Errorf("%s export: %w", x.Stem, err)
			}
			return Built{FileName: ex.FileName(x.Stem, format, offset), ContentType: ContentType(format), Rows: rows}, nil
		},
	}
}

// walk reads the stored ask's list to its end through the list's own request, so the file holds what
// the list shows that member.
func (x ListExport[T, Q]) walk(asked url.Values) Walk[T] {
	return func(ctx context.Context, yield func(T) bool) error {
		q := maps.Clone(asked)
		q.Del("cursor")
		q.Set("page_size", strconv.Itoa(ExportPageSize))
		for {
			r, err := http.NewRequestWithContext(ctx, http.MethodGet, "/?"+q.Encode(), nil)
			if err != nil {
				return fmt.Errorf("list request: %w", err)
			}
			list, ok := x.Request(discardResponse{}, r)
			if !ok {
				return errors.New("the stored ask no longer reads as a list request")
			}
			items, next, err := x.Page(ctx, list)
			if err != nil {
				return err
			}
			for _, v := range items {
				if !yield(v) {
					return nil
				}
			}
			if next == "" {
				return nil
			}
			q.Set("cursor", next)
		}
	}
}

// discardResponse takes the problem a list's request parser writes: the job has nobody to answer.
type discardResponse struct{}

func (discardResponse) Header() http.Header         { return http.Header{} }
func (discardResponse) Write(b []byte) (int, error) { return len(b), nil }
func (discardResponse) WriteHeader(int)             {}
