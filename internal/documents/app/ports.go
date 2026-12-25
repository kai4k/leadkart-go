package app

import "github.com/leadkart/leadkart-go/internal/documents/app/printdoc"

// PageLayouter lays a document out as the page a browser prints, one copy for each label.
type PageLayouter interface {
	Render(name string, data printdoc.Picturer, labels []string) ([]byte, error)
}
