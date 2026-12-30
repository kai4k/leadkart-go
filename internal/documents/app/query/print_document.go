package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

// PrintDocumentHandler reads what one business document prints; the page that shows it is the web's.
// Nothing is kept: every read answers the record as it is now.
type PrintDocumentHandler struct {
	kinds   kind.Registry
	loaders printdoc.Loaders
	labels  printdoc.LabelReader
}

// NewPrintDocumentHandler wires the handler.
func NewPrintDocumentHandler(kinds kind.Registry, loaders printdoc.Loaders, labels printdoc.LabelReader) PrintDocumentHandler {
	if kinds == nil || loaders == nil || labels == nil {
		panic("query: NewPrintDocumentHandler needs every dependency")
	}
	return PrintDocumentHandler{kinds: kinds, loaders: loaders, labels: labels}
}

// Handle answers the print data of a kind: kind.ErrUnknown, printdoc.ErrSourceNotFound and
// printdoc.ErrSourceNotReady refuse it.
func (h PrintDocumentHandler) Handle(ctx context.Context, q printdoc.Request) (printdoc.Header, error) {
	entry, err := h.kinds.Entry(string(q.Kind))
	if err != nil {
		return nil, err
	}
	loader, ok := h.loaders[entry.Slug]
	if !ok {
		return nil, fmt.Errorf("%w: %s has no loader", kind.ErrUnknown, string(entry.Slug))
	}
	doc, err := loader.Load(ctx, q.LoadQuery)
	if err != nil {
		return nil, fmt.Errorf("print %s: %w", entry.Slug, err)
	}
	head := doc.Head()
	if entry.LabelsConfigurable {
		if head.Meta.CopyLabels, err = h.labels.CopyLabels(ctx, q.TenantID, entry.Slug); err != nil {
			return nil, fmt.Errorf("print %s: copy labels: %w", entry.Slug, err)
		}
	}
	head.LayoutVersion = entry.LayoutVersion
	return doc, nil
}
