package ports

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/imports/app"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// Wire codes of the Import inbox's answers (ADR 0081), beside the import log's.
const (
	// ErrCodeInvalidRowID — `{rowId}` is not a UUID.
	ErrCodeInvalidRowID = "invalid_row_id"
	// ErrCodeInboxRowNotFound — no row of the company with that id of a kind the caller may import.
	ErrCodeInboxRowNotFound = "inbox_row_not_found"
	// ErrCodeInboxRowClosed — the row is resolved or dismissed already.
	ErrCodeInboxRowClosed = "inbox_row_closed"
	// ErrCodeVersionConflict — the row changed since the caller read it.
	ErrCodeVersionConflict = "version_conflict"
	// ErrCodeInboxRowDuplicate — the edit makes the row the same as another open row (same kind, key
	// and payload): that row is the one to retry.
	ErrCodeInboxRowDuplicate = "inbox_row_duplicate"
	// ErrCodeInboxPayloadInvalid — the edited payload is not the kind's row, or changes its source key.
	ErrCodeInboxPayloadInvalid = "inbox_payload_invalid"
	// ErrCodeInboxDismissInvalid — the dismissal's reason is blank, too long or holds a refused character.
	ErrCodeInboxDismissInvalid = "inbox_dismiss_invalid"
	// ErrCodeInvalidBody — the body is not the route's JSON object (an unknown member, version missing).
	ErrCodeInvalidBody = "invalid_body"
)

// mayImport reports, for the caller on ctx, whether they may import a per-row kind: the kind's import
// permission (authn.ImportPermission: design D5, the permission that runs the kind).
func mayImport(ctx context.Context) func(bulkimport.Kind) bool {
	return func(k bulkimport.Kind) bool {
		perm, ok := authn.ImportPermission(k)
		return ok && k.LandsPerRow() && authn.Satisfies(ctx, perm)
	}
}

// handleListInbox is GET /api/v1/imports/inbox?kind=&kind=&import_id=&status=&cursor=&page_size=: the
// company's inbox rows of the kinds asked (none: every kind the caller may import), newest first.
func handleListInbox(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		q := r.URL.Query()
		kinds, ok := inboxKinds(w, r, q["kind"])
		if !ok {
			return
		}
		status := inbox.Status(q.Get("status"))
		switch status {
		case "":
			status = inbox.StatusOpen
		case inbox.StatusOpen, inbox.StatusResolved, inbox.StatusDismissed:
		default:
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, "status must be open, resolved or dismissed")
			return
		}
		importID := q.Get("import_id")
		if importID != "" {
			if importID, ok = authn.CanonicalID(importID); !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, "import_id must be a UUID")
				return
			}
		}
		cursor, err := pagination.Decode(q.Get("cursor"), pagination.BindTenant(pagination.ListImportsInbox, effTenant))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "invalid cursor")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		page, err := a.Queries.ListInbox.Handle(r.Context(), query.ListInboxQuery{TenantID: tenant.ID(effTenant), Kinds: kinds,
			ImportID: importID, Status: status, Cursor: cursor, PageSize: size})
		if err != nil {
			log.ErrorContext(r.Context(), "list inbox failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := ListInboxResponse{Items: make([]InboxRowSummaryDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, inboxSummaryDto(v, callerIsStaff(r.Context())))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// inboxKinds reads the `kind` filters: each a per-row kind (400 invalid_filter) the caller may import
// (403 forbidden); none asked is every per-row kind the caller may import.
func inboxKinds(w http.ResponseWriter, r *http.Request, raw []string) ([]bulkimport.Kind, bool) {
	may := mayImport(r.Context())
	if len(raw) == 0 {
		var kinds []bulkimport.Kind
		for _, k := range bulkimport.Kinds() {
			if may(k) {
				kinds = append(kinds, k)
			}
		}
		return kinds, true
	}
	kinds := make([]bulkimport.Kind, 0, len(raw))
	for _, s := range raw {
		k, known := bulkimport.ParseKind(s)
		if !known || !k.LandsPerRow() {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, "kind must be one of the workbook kinds")
			return nil, false
		}
		kinds = append(kinds, k)
	}
	for _, k := range kinds {
		if !may(k) {
			httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "")
			return nil, false
		}
	}
	return kinds, true
}

// handleGetInboxRow is GET /api/v1/imports/inbox/{rowId}: one row with the rows waiting for it.
// Another company's row and a row of a kind the caller may not import are both 404.
func handleGetInboxRow(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parseRowID(w, r)
		if !ok {
			return
		}
		d, err := readInboxRow(r.Context(), a, tenant.ID(effTenant), id)
		switch {
		case errors.Is(err, query.ErrInboxRowNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeInboxRowNotFound, "")
		case err != nil:
			log.ErrorContext(r.Context(), "get inbox row failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
		default:
			httpanswer.WriteJSON(w, http.StatusOK, d)
		}
	})
}

// readInboxRow is the GET's loader, which the edit and the dismissal answer with too (ADR 0074).
func readInboxRow(ctx context.Context, a app.Application, tid tenant.ID, id inbox.ID) (InboxRowDto, error) {
	v, err := a.Queries.GetInboxRow.Handle(ctx, query.GetInboxRowQuery{TenantID: tid, ID: id, May: mayImport(ctx)})
	if err != nil {
		return InboxRowDto{}, err
	}
	d := InboxRowDto{InboxRowSummaryDto: inboxSummaryDto(v, callerIsStaff(ctx)), WaitingChildren: make([]InboxChildDto, 0, len(v.WaitingChildren)),
		WaitingChildrenTotal: v.WaitingChildrenTotal}
	for _, c := range v.WaitingChildren {
		d.WaitingChildren = append(d.WaitingChildren, InboxChildDto{ID: c.ID, Kind: c.Kind, SourceKey: c.SourceKey, Status: string(c.Status)})
	}
	return d, nil
}

// inboxSummaryDto is the wire shape of one row. Staff who edited it read as edited_by_support; the staff
// person is named to platform operators only (ADR 0076: never to the company).
func inboxSummaryDto(v query.InboxRowView, staff bool) InboxRowSummaryDto {
	d := InboxRowSummaryDto{ID: v.ID, ImportID: v.ImportID, Kind: v.Kind, SourceKey: v.SourceKey, Status: string(v.Status),
		Payload: v.Payload, Reasons: v.Reasons, WaitingFor: v.WaitingFor, RecordID: v.RecordID, ResolvedState: v.ResolvedState,
		DismissReason: v.DismissReason, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, Version: v.Version,
		EditedAt: v.EditedAt, EditedByMembershipID: v.EditedByMembershipID, EditedBySupport: v.EditedByOperatorPersonID != ""}
	if staff {
		d.EditedByOperatorPersonID = v.EditedByOperatorPersonID
	}
	return d
}

// handleEditInboxRow is PATCH /api/v1/imports/inbox/{rowId} with {version, payload}: the open row's payload
// is replaced (a JSON object of strings whose source_key is the row's own, or, on a keyless row, a key it
// names) and nothing lands; the row's owning module retries it. 200 is the row as its GET answers it.
func handleEditInboxRow(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, id, ok := inboxWrite(w, r)
		if !ok {
			return
		}
		var req InboxRowEditRequest
		if !decodeInboxBody(w, r, &req) || !versionGiven(w, req.Version) {
			return
		}
		if len(req.Payload) == 0 {
			httpanswer.WriteFieldProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "an edit names the row's payload",
				map[string][]string{"payload": {bulkimport.CodeRequired}})
			return
		}
		err := a.Commands.EditRow.Handle(r.Context(), command.EditRow{TenantID: tid, Actor: actor, May: mayImport(r.Context()),
			RowID: id, Version: *req.Version, Payload: req.Payload})
		answerInboxWrite(w, r, log, a, "edit inbox row", tid, id, err, func(d InboxRowDto) any { return d })
	})
}

// handleDismissInboxRow is POST /api/v1/imports/inbox/{rowId}/dismiss with {version, reason}: the row
// is closed for good and its open children told their parent was dismissed; 200 is the row as its GET
// answers it.
func handleDismissInboxRow(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, id, ok := inboxWrite(w, r)
		if !ok {
			return
		}
		var req DismissInboxRowRequest
		if !decodeInboxBody(w, r, &req) || !versionGiven(w, req.Version) {
			return
		}
		err := a.Commands.DismissRow.Handle(r.Context(), command.DismissRow{TenantID: tid, Actor: actor, May: mayImport(r.Context()),
			RowID: id, Version: *req.Version, Reason: req.Reason})
		answerInboxWrite(w, r, log, a, "dismiss inbox row", tid, id, err, func(d InboxRowDto) any { return d })
	})
}

// inboxWrite reads what both writes need: the company, who acts (a member, or the operator of an
// impersonation session) and the row id.
func inboxWrite(w http.ResponseWriter, r *http.Request) (tenant.ID, bulkimport.Actor, inbox.ID, bool) {
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok || effTenant == "" {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
		return "", bulkimport.Actor{}, "", false
	}
	actor, ok := authn.ImportActor(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
		return "", bulkimport.Actor{}, "", false
	}
	id, ok := parseRowID(w, r)
	return tenant.ID(effTenant), actor, id, ok
}

// answerInboxWrite answers a write: its refusal, or the row as its GET answers it (ADR 0074), shaped by
// answer.
func answerInboxWrite(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, what string, tid tenant.ID, id inbox.ID, err error,
	answer func(InboxRowDto) any,
) {
	httpanswer.Answer(w, r, httpanswer.Mutation[any]{
		Log: log, What: "read the inbox row after " + what, Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { mapInboxError(w, r, log, what, err) },
		Read: func(ctx context.Context) (any, error) {
			d, err := readInboxRow(ctx, a, tid, id)
			if err != nil {
				return nil, err
			}
			return answer(d), nil
		},
		Hidden:    func(err error) bool { return errors.Is(err, query.ErrInboxRowNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

// mapInboxError writes the refusal of an edit or a dismissal.
func mapInboxError(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	var (
		payload *command.PayloadError
		text    *humantext.Error
		twin    *inbox.OpenTwinError
	)
	switch {
	case errors.Is(err, inbox.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeInboxRowNotFound, "")
	case errors.Is(err, inbox.ErrClosed):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeInboxRowClosed, "the row is resolved or dismissed already")
	case errors.Is(err, inbox.ErrVersionConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeVersionConflict, "the row changed since you read it")
	case errors.As(err, &twin):
		httpanswer.WriteJSON(w, http.StatusConflict, TwinProblem{
			Problem:   httpanswer.NewProblem(http.StatusConflict, ErrCodeInboxRowDuplicate, "another open row of the inbox is the same row; dismiss that one, or retry it from its module"),
			TwinRowID: twin.TwinID.String(),
		})
	case errors.Is(err, inbox.ErrOpenTwin): // the twin moved on before it could be named
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeInboxRowDuplicate,
			"another open row of the inbox is the same row; dismiss that one, or retry it from its module")
	case errors.As(err, &payload):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeInboxPayloadInvalid, map[string][]string{payload.Field: {payload.Code}})
	case errors.Is(err, inbox.ErrInvalid) && errors.As(err, &text):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeInboxDismissInvalid, map[string][]string{text.Field: {text.WireCode()}})
	case bulkimporthttp.WriteError(w, err): // a key or a record another transaction took meanwhile: 409 import_conflict
	default:
		log.ErrorContext(r.Context(), what+" failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

// decodeInboxBody reads the body strictly into dst under the body limit: exactly one JSON object, no
// unknown member (400 invalid_body).
func decodeInboxBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "the body is one JSON object")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, httpmw.DefaultMaxBodyBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		if _, extra := dec.Token(); !errors.Is(extra, io.EOF) {
			err = errors.New("data after the object")
		}
	}
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "the body is one JSON object with the route's members only")
		return false
	}
	return true
}

// versionGiven answers 400 naming version when the body has none: a write names the version it read.
func versionGiven(w http.ResponseWriter, v *int64) bool {
	if v == nil {
		httpanswer.WriteFieldProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "a write names the version it read",
			map[string][]string{"version": {bulkimport.CodeRequired}})
		return false
	}
	return true
}

// parseRowID canonicalises {rowId} (any spelling uuid.Parse accepts); else 400.
func parseRowID(w http.ResponseWriter, r *http.Request) (inbox.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("rowId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidRowID, "rowId must be a UUID")
		return "", false
	}
	return inbox.ID(id), true
}
