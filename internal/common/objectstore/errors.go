package objectstore

import "errors"

var (
	// ErrObjectExists is returned when the key already holds an object; Put never overwrites one.
	ErrObjectExists = errors.New("objectstore: object already exists")
	// ErrObjectNotFound is returned when the key holds no object.
	ErrObjectNotFound = errors.New("objectstore: object not found")
	// ErrRetentionNotConfigured is returned when the bucket does not keep its objects for long enough.
	ErrRetentionNotConfigured = errors.New("objectstore: the bucket has no compliance-mode Object Lock retention of the required length")
)
