package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/exports/app"
	"github.com/leadkart/leadkart-go/internal/exports/app/query"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

type exportDTO struct {
	Status    string    `json:"status"`
	Format    string    `json:"format"`
	FileName  string    `json:"file_name,omitzero"`
	Rows      int       `json:"rows"`
	ReadyAt   time.Time `json:"ready_at,omitzero"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// exportQuery reads the caller and the path id; false means the refusal is already written.
func exportQuery(w http.ResponseWriter, r *http.Request) (query.GetExportQuery, bool) {
	tenantID, memberID, ok := authn.ExportCaller(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeForbidden, "no member")
		return query.GetExportQuery{}, false
	}
	id, ok := httpanswer.PathID(w, r, "id")
	if !ok {
		return query.GetExportQuery{}, false
	}
	return query.GetExportQuery{TenantID: tenantID, MembershipID: memberID, ID: exportrequest.ID(id)}, true
}

func handleGetExport(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, ok := exportQuery(w, r)
		if !ok {
			return
		}
		e, err := a.Queries.GetExport.Handle(r.Context(), q)
		if err != nil {
			writeExportError(w, r, log, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, exportDTO{
			Status: e.Status, Format: e.Format, FileName: e.FileName, Rows: e.Rows,
			ReadyAt: e.ReadyAt, ExpiresAt: e.ExpiresAt,
		})
	})
}

func handleGetExportFile(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, ok := exportQuery(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		file, err := a.Queries.OpenExportFile.Handle(ctx, query.OpenExportFileQuery{
			GetExportQuery: q,
			Can:            func(p string) bool { return authn.Satisfies(ctx, p) },
		})
		if err != nil {
			writeExportError(w, r, log, err)
			return
		}
		defer func() { _ = file.Body.Close() }()
		authn.NoteExport(ctx, authn.ExportRecord{Format: file.Format, Rows: file.Rows, Route: file.Route})
		tablehttp.Download(w, r, file.FileName, tablehttp.ContentType(tablehttp.Format(file.Format)), file.Body)
	})
}

func writeExportError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, exportrequest.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeExportNotFound, "export not found")
	case errors.Is(err, exportrequest.ErrNotReady):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeExportNotReady, "the file is not ready")
	case errors.Is(err, exportrequest.ErrExpired):
		httpanswer.WriteProblem(w, http.StatusGone, errCodeExportExpired, "the file has expired; export again")
	case errors.Is(err, query.ErrForbidden):
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeForbidden, "you no longer have permission for this export")
	default:
		log.ErrorContext(r.Context(), "exports: request failed", "err", err, "path", r.URL.Path)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "internal error")
	}
}
