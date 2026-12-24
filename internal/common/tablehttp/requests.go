package tablehttp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// Builder makes one kind of export for the job (ADR 0094). The host registers one per POST route.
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

// codeExportPendingLimit is the refusal of [ErrPendingLimit].
const codeExportPendingLimit = "export_pending_limit"

// pendingRetryAfter is how long a refused member is told to wait; a build usually ends sooner.
const pendingRetryAfter = "60"

// AcceptSpec is one POST export route's ask.
type AcceptSpec struct {
	// Route and Name are the route's [Builder]'s.
	Route, Name string
	// Formats the route offers; with one, the query may leave format out.
	Formats []Format
	// List and TextParams say what the audit keeps of the query.
	List       *listquery.ListSpec
	TextParams []string
	// Probe, when set, refuses an over-cap list before a request is stored.
	Probe Probe
	Note  Note
}

// Accept answers an ask for a file with 202 and the id to poll. Every refusal is noted too.
func (ex *Exporter) Accept(w http.ResponseWriter, r *http.Request, req Requester, a AcceptSpec) {
	q := r.URL.Query()
	o := Outcome{Params: AuditParams(q, a.List, a.TextParams)}
	refuse := func(ref *Refusal) {
		o.Refused = true
		a.Note(r.Context(), o)
		ref.Write(w)
	}
	fail := func(err error) {
		ex.log.ErrorContext(r.Context(), "export: accept", "err", err, "path", r.URL.Path)
		refuse(&Refusal{Status: http.StatusInternalServerError, Code: "internal_error", Message: "internal server error"})
	}
	raw := q.Get("format")
	if raw == "" && len(a.Formats) == 1 {
		raw = string(a.Formats[0])
	}
	format, refusal := ParseFormat(raw, a.Formats...)
	if refusal != nil {
		refuse(refusal)
		return
	}
	o.Format = format
	if a.Probe != nil {
		n, err := a.Probe(r.Context(), maxRows(format)+1)
		var ref *Refusal
		switch {
		case errors.As(err, &ref):
			refuse(ref)
			return
		case err != nil:
			fail(err)
			return
		}
		if n > maxRows(format) {
			refuse(tooLarge(format, "download CSV or narrow the filters"))
			return
		}
	}
	id, err := req.Request(r.Context(), a.Route, a.Name, format, q)
	switch {
	case errors.Is(err, ErrPendingLimit):
		w.Header().Set("Retry-After", pendingRetryAfter)
		refuse(&Refusal{Status: http.StatusTooManyRequests, Code: codeExportPendingLimit, Message: "wait for your pending exports to finish"})
	case err != nil:
		fail(err)
	default:
		a.Note(r.Context(), o)
		httpanswer.WriteJSON(w, http.StatusAccepted, struct {
			ID string `json:"id"`
		}{id})
	}
}
