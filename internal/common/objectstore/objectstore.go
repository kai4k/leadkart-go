// Package objectstore is the S3-compatible object store: written-once documents (ADR 0091) and
// short-lived export files (ADR 0094).
package objectstore

import (
	"context"
	"errors"
	"io"
)

// Unconfigured is the store of a development run with no object store set: every call fails, so only
// what needs the store does. Production refuses to start without one (config.Validate).
type Unconfigured struct{}

var errUnconfigured = errors.New("objectstore: no object store is configured (LEADKART_OBJECT_STORE__ENDPOINT)")

// Put fails: no store is configured.
func (Unconfigured) Put(context.Context, string, []byte, string) error { return errUnconfigured }

// PutFile fails: no store is configured.
func (Unconfigured) PutFile(context.Context, string, string, string) error { return errUnconfigured }

// Get fails: no store is configured.
func (Unconfigured) Get(context.Context, string) (io.ReadCloser, int64, error) {
	return nil, 0, errUnconfigured
}

// CheckRetention fails: no store is configured.
func (Unconfigured) CheckRetention(context.Context, int) error { return errUnconfigured }
