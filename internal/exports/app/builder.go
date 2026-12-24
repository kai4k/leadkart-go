package app

import (
	"context"
	"io"
	"net/url"
)

// Builder makes one kind of export. The host registers one per POST route.
type Builder struct {
	// Name is what the user is told the export is, e.g. "ITC-04".
	Name string
	// Route is the POST route's r.Pattern, verbatim.
	Route string
	// Permissions are all re-checked by the download.
	Permissions []string
	// IfHeld widen the file when the requester holds them, so the download re-checks those they held.
	IfHeld []string
	// Build writes the file of one ask; ctx carries the requester's claims.
	Build func(ctx context.Context, format string, q url.Values, w io.Writer) (Built, error)
}

// Built describes a written file.
type Built struct {
	FileName    string
	ContentType string
	Rows        int
}
