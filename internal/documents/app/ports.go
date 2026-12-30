package app

import (
	"context"
	"io"

	"github.com/leadkart/leadkart-go/internal/common/objectstore"
)

// Errors of the object store.
var (
	// ErrObjectExists: the key already holds an object; an object is never overwritten.
	ErrObjectExists = objectstore.ErrObjectExists
	// ErrObjectNotFound: the key holds no object.
	ErrObjectNotFound = objectstore.ErrObjectNotFound
	// ErrRetentionNotConfigured: the bucket does not keep its objects for long enough.
	ErrRetentionNotConfigured = objectstore.ErrRetentionNotConfigured
)

// ObjectStore is the S3-compatible bucket that holds uploaded images. It has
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
