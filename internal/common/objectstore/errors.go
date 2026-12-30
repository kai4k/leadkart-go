package objectstore

import "errors"

var (
	// ErrObjectExists is returned when the key already holds an object; Put never overwrites one.
	ErrObjectExists = errors.New("objectstore: object already exists")
	// ErrObjectNotFound is returned when the key holds no object.
	ErrObjectNotFound = errors.New("objectstore: object not found")
)
