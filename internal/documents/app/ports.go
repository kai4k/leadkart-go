package app

import (
	"context"
	"errors"
	"io"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
)

// Errors of the object store.
var (
	// ErrObjectExists: the key already holds an object; an object is never overwritten.
	ErrObjectExists = errors.New("documents: object already exists")
	// ErrObjectNotFound: the key holds no object.
	ErrObjectNotFound = query.ErrObjectNotFound
	// ErrRetentionNotConfigured: the bucket does not keep its objects for long enough.
	ErrRetentionNotConfigured = errors.New("documents: the bucket has no compliance-mode Object Lock retention of the required length")
)

// ObjectStore is the S3-compatible bucket that holds uploaded images and rendered documents. It has
// no delete and no overwrite: what is archived stays as it was written.
type ObjectStore interface {
	// Put writes body under a key that holds nothing yet (ErrObjectExists otherwise).
	Put(ctx context.Context, key string, body []byte, contentType string) error
	// Get opens the object of key and tells its size (ErrObjectNotFound).
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
	// CheckRetention fails unless the bucket's default retention is Object Lock in compliance mode
	// for at least minYears (ErrRetentionNotConfigured).
	CheckRetention(ctx context.Context, minYears int) error
}

// PDFRenderer prints rendered pages.
type PDFRenderer interface {
	// Convert prints one page as a PDF (ErrRendererUnavailable).
	Convert(ctx context.Context, p printdoc.Page) ([]byte, error)
	// Merge joins PDFs in the given order (ErrRendererUnavailable).
	Merge(ctx context.Context, pdfs [][]byte) ([]byte, error)
}

// PageLayouter lays one labelled copy of a document out as a page to print.
type PageLayouter interface {
	Render(name string, data printdoc.Picturer, copyLabel string) (printdoc.Page, error)
}
