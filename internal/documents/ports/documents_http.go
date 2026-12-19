package ports

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// rendererRetrySeconds is what a 503 tells the caller to wait.
const rendererRetrySeconds = "5"

var dispositions = map[string]string{"": "inline", "inline": "inline", "attachment": "attachment"}

var variants = map[string]rendition.Variant{
	"": rendition.VariantPrint, "print": rendition.VariantPrint, "share": rendition.VariantShare,
}

// renderAuthorOf is who asked for the print, by the same rule as [authorOf].
func renderAuthorOf(a bulkimport.Actor) rendition.Author {
	if a.MembershipID != uuid.Nil {
		return rendition.Author{MembershipID: membership.ID(a.MembershipID.String())}
	}
	return rendition.Author{OperatorPersonID: a.OperatorPersonID.String()}
}

// documentKind names the path's kind and source, and holds the kind's read permission. It answers
// the refusal itself.
func documentKind(w http.ResponseWriter, r *http.Request, a app.Application) (kind.Entry, string, bool) {
	entry, err := a.Kinds.Entry(r.PathValue("kindId"))
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeDocumentNotFound, "")
		return kind.Entry{}, "", false
	}
	if !authn.Satisfies(r.Context(), entry.ReadPermission) {
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "")
		return kind.Entry{}, "", false
	}
	sourceID, ok := httpanswer.PathID(w, r, "sourceId")
	return entry, sourceID, ok
}

// periodOf reads from/to of a kind printed for a period; other kinds ignore them.
func periodOf(w http.ResponseWriter, r *http.Request, e kind.Entry) (printdoc.Params, bool) {
	if !e.TakesPeriod {
		return printdoc.Params{}, true
	}
	p := printdoc.Params{From: r.URL.Query().Get("from"), To: r.URL.Query().Get("to")}
	return p, validPeriod(w, p)
}

// validPeriod checks the days of a period; it answers the refusal itself.
func validPeriod(w http.ResponseWriter, p printdoc.Params) bool {
	for _, side := range [...]struct{ field, day string }{{"from", p.From}, {"to", p.To}} {
		if side.day == "" {
			continue
		}
		if _, err := time.Parse(time.DateOnly, side.day); err != nil {
			fieldRefused(w, side.field, "invalid")
			return false
		}
	}
	return true
}

// renderRequest reads the whole request into the command; it answers the refusal itself.
func renderRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (command.RenderDocumentCommand, string, bool) {
	var none command.RenderDocumentCommand
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	actor, actorOK := authn.ImportActor(r.Context())
	if !ok || !actorOK {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
		return none, "", false
	}
	entry, sourceID, ok := documentKind(w, r, a)
	if !ok {
		return none, "", false
	}
	variant, ok := variants[r.URL.Query().Get("variant")]
	if !ok {
		fieldRefused(w, "variant", "invalid")
		return none, "", false
	}
	disposition, ok := dispositions[r.URL.Query().Get("disposition")]
	if !ok {
		fieldRefused(w, "disposition", "invalid")
		return none, "", false
	}
	params, ok := periodOf(w, r, entry)
	if !ok {
		return none, "", false
	}
	scope, err := resolveScope(r.Context(), a.LeadTeam, entry)
	if err != nil {
		writeDocumentError(w, r, log, err)
		return none, "", false
	}
	return command.RenderDocumentCommand{
		TenantID: tenant.ID(effTenant), Kind: entry.Slug, SourceID: sourceID, Variant: variant,
		Params: params, Scope: scope, By: renderAuthorOf(actor), Trigger: rendition.TriggerRequested,
	}, disposition, true
}

func writeDocumentError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, kind.ErrUnknown) || errors.Is(err, printdoc.ErrSourceNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeDocumentNotFound, "")
	case errors.Is(err, printdoc.ErrSourceNotReady):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDocumentNotReady, "")
	case errors.Is(err, printdoc.ErrRendererUnavailable):
		log.WarnContext(r.Context(), "documents renderer unavailable", "error", err)
		w.Header().Set("Retry-After", rendererRetrySeconds)
		httpanswer.WriteProblem(w, http.StatusServiceUnavailable, ErrCodeRendererUnavailable, "")
	default:
		log.ErrorContext(r.Context(), "document request failed", "error", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

// unsafeName is what a file name does not carry: separators, quotes, controls and non-ASCII.
var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._ -]+`)

// fileNameOf is the document's number as a file name.
func fileNameOf(number string) string {
	return unsafeName.ReplaceAllString(number, "-") + ".pdf"
}

func handleGetDocument(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cmd, disposition, ok := renderRequest(w, r, log, a)
		if !ok {
			return
		}
		res, err := a.Commands.RenderDocument.Handle(r.Context(), cmd)
		if err != nil {
			writeDocumentError(w, r, log, err)
			return
		}
		defer func() { _ = res.Body.Close() }()
		h := w.Header()
		h.Set("Content-Type", "application/pdf")
		h.Set("Content-Length", strconv.FormatInt(res.Rendition.SizeBytes(), 10))
		h.Set("Content-Disposition", disposition+`; filename="`+fileNameOf(res.Rendition.Number())+`"`)
		h.Set("Cache-Control", "private, no-store")
		if _, err := io.Copy(w, res.Body); err != nil {
			log.WarnContext(r.Context(), "document not delivered", "error", err)
		}
	})
}
