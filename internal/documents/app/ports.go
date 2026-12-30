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
)

// ObjectStore holds uploaded files. It has no delete and no overwrite: what is kept stays as it was
// written.
type ObjectStore interface {
	// Put writes body under a key that holds nothing yet (ErrObjectExists otherwise).
	Put(ctx context.Context, key string, body []byte, contentType string) error
	// Get opens the object of key and tells its size (ErrObjectNotFound).
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
}
