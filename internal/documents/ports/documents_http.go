package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
)

// linkAuthorOf is who asked for the link, by the same rule as [authorOf].
func linkAuthorOf(a bulkimport.Actor) sharelink.Author {
	if a.MembershipID != uuid.Nil {
		return sharelink.Author{MembershipID: memberid.ID(a.MembershipID.String())}
	}
	return sharelink.Author{OperatorPersonID: a.OperatorPersonID.String()}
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

func writeDocumentError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, kind.ErrUnknown) || errors.Is(err, printdoc.ErrSourceNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeDocumentNotFound, "")
	case errors.Is(err, printdoc.ErrSourceNotReady):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDocumentNotReady, "")
	default:
		log.ErrorContext(r.Context(), "document request failed", "error", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

// handleGetDocument answers what the document prints, as data.
func handleGetDocument(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		entry, sourceID, ok := documentKind(w, r, a)
		if !ok {
			return
		}
		params, ok := periodOf(w, r, entry)
		if !ok {
			return
		}
		scope, err := resolveScope(r.Context(), a.LeadTeam, entry)
		if err != nil {
			writeDocumentError(w, r, log, err)
			return
		}
		doc, err := a.Queries.PrintDocument.Handle(r.Context(), printdoc.Request{Kind: entry.Slug, LoadQuery: printdoc.LoadQuery{
			TenantID: tenancy.ID(effTenant), SourceID: sourceID, Scope: scope, Params: params,
		}})
		if err != nil {
			writeDocumentError(w, r, log, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		httpanswer.WriteJSON(w, http.StatusOK, doc)
	})
}
