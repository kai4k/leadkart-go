package tablehttp

import (
	"context"
	"errors"
	"io"
	"net/url"
)

// Builder makes one kind of export for the job (ADR 0094). The host registers one per POST route.
type Builder struct {
	// Name is what the user is told the export is, e.g. "ITC-04".
	Name string
	// Route is the POST route's r.Pattern, verbatim.
	Route string
	// Permissions are all re-checked by the download.
	Permissions []string
	// Build writes the file of one ask; ctx carries the requester's claims.
	Build func(ctx context.Context, format Format, q url.Values, w io.Writer) (Built, error)
}

// Built describes a written file.
type Built struct {
	FileName    string
	ContentType string
	Rows        int
}

// Requester records an ask for a file and answers the id to poll.
type Requester interface {
	Request(ctx context.Context, route, name string, format Format, q url.Values) (id string, err error)
}

// ErrPendingLimit is a member's refusal for too many exports waiting (429 export_pending_limit).
var ErrPendingLimit = errors.New("tablehttp: too many pending exports")
