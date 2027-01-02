package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

// AddEmployeeDocumentRoutes serves the members' documents.
func AddEmployeeDocumentRoutes(mux *http.ServeMux, log *slog.Logger, docs app.EmployeeDocuments, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	p := permission.IdentityPermissions
	writable := authn.TenantScopeWritable
	manage := authn.RequirePermission(verifier, stampValidator, p.Users.Employment.Manage)
	selfOrManage := authn.RequirePermissionOrSelf(verifier, stampValidator, "userId", p.Users.Employment.Manage)
	mux.Handle("GET /api/v1/users/{userId}/documents", selfOrManage(handleListEmployeeDocuments(log, docs)))
	mux.Handle("POST /api/v1/users/{userId}/documents", writable(manage(handleAddEmployeeDocument(log, docs))))
	mux.Handle("POST /api/v1/users/{userId}/documents/{documentId}/archivals", writable(manage(handleArchiveEmployeeDocument(log, docs))))
	mux.Handle("POST /api/v1/users/{userId}/documents/{documentId}/export", authn.RejectTenantScope(selfOrManage(handleExportEmployeeDocument(log, docs))))
}

type employeeDocumentUploader struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type employeeDocumentResponse struct {
	ID            string                   `json:"id"`
	Kind          string                   `json:"kind"`
	Title         string                   `json:"title"`
	ContentType   string                   `json:"content_type"`
	SizeBytes     int64                    `json:"size_bytes"`
	UploadedBy    employeeDocumentUploader `json:"uploaded_by"`
	UploadedAt    time.Time                `json:"uploaded_at"`
	ArchivedAt    *time.Time               `json:"archived_at,omitzero"`
	ArchiveReason string                   `json:"archive_reason,omitempty"`
}

type employeeDocumentsResponse struct {
	Items      []employeeDocumentResponse `json:"items"`
	HasMore    bool                       `json:"has_more"`
	NextCursor string                     `json:"next_cursor,omitempty"`
}

type addEmployeeDocumentRequest struct {
	FileID string `json:"file_id"`
	Kind   string `json:"kind"`
	Title  string `json:"title"`
}

type archiveEmployeeDocumentRequest struct {
	Reason string `json:"reason"`
}

func toEmployeeDocumentResponse(v query.EmployeeDocumentView) employeeDocumentResponse {
	out := employeeDocumentResponse{
		ID: string(v.ID), Kind: string(v.Kind), Title: v.Title, ContentType: v.ContentType, SizeBytes: v.SizeBytes,
		UploadedBy: employeeDocumentUploader{ID: v.UploadedBy.MembershipID.String(), Name: v.UploadedByName},
		UploadedAt: v.UploadedAt, ArchiveReason: v.ArchiveReason,
	}
	if v.UploadedBy.MembershipID == "" {
		out.UploadedBy.Name = "LeadKart"
	}
	if !v.ArchivedAt.IsZero() {
		out.ArchivedAt = &v.ArchivedAt
	}
	return out
}

// documentMember reads the tenant and member every route is about.
func documentMember(w http.ResponseWriter, r *http.Request) (tenancy.ID, memberid.ID, bool) {
	tid, ok := tenancy.FromContext(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
		return "", "", false
	}
	member, ok := parseUserIDPath(w, r)
	return tid, member, ok
}

// documentAuthor is the member acting in the company, or the LeadKart person behind the call.
func documentAuthor(ctx context.Context) employeedocument.Author {
	actor, _ := authn.ImportActor(ctx)
	if actor.MembershipID != uuid.Nil {
		return employeedocument.Author{MembershipID: memberid.ID(actor.MembershipID.String())}
	}
	return employeedocument.Author{OperatorPersonID: actor.OperatorPersonID.String()}
}

func handleListEmployeeDocuments(log *slog.Logger, docs app.EmployeeDocuments) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, member, ok := documentMember(w, r)
		if !ok {
			return
		}
		var archived bool
		if raw := r.URL.Query().Get("archived"); raw != "" {
			var err error
			if archived, err = strconv.ParseBool(raw); err != nil {
				httpanswer.WriteFieldProblem(w, http.StatusUnprocessableEntity, httpanswer.ErrCodeValidationFailed, "archived must be true or false", map[string][]string{"archived": {"invalid"}})
				return
			}
		}
		after, err := pagination.Decode(r.URL.Query().Get("cursor"), pagination.BindTenant(pagination.ListIdentityEmployeeDocuments, tid))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "cursor failed to decode; retry without it to fetch first page")
			return
		}
		page, found, err := docs.Queries.List(r.Context(), tid, query.AuthorityFrom(r.Context()), member, archived, after)
		if err != nil {
			writeEmployeeDocumentError(w, log, r, err)
			return
		}
		if !found {
			writeEmployeeDocumentError(w, log, r, command.ErrUserNotFound)
			return
		}
		out := employeeDocumentsResponse{Items: make([]employeeDocumentResponse, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for i, v := range page.Items {
			out.Items[i] = toEmployeeDocumentResponse(v)
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleAddEmployeeDocument(log *slog.Logger, docs app.EmployeeDocuments) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, member, ok := documentMember(w, r)
		if !ok {
			return
		}
		var body addEmployeeDocumentRequest
		if !decodeFullBody(w, r, &body) {
			return
		}
		id, err := docs.Commands.Add(r.Context(), command.AddEmployeeDocumentCommand{
			TenantID: tid, Member: member, Kind: employeedocument.Kind(body.Kind), Title: body.Title, FileID: body.FileID,
			By: documentAuthor(r.Context()), Actor: query.AuthorityFrom(r.Context()),
		})
		if err != nil {
			writeEmployeeDocumentError(w, log, r, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, map[string]string{"id": string(id)})
	})
}

func handleArchiveEmployeeDocument(log *slog.Logger, docs app.EmployeeDocuments) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, member, ok := documentMember(w, r)
		if !ok {
			return
		}
		id, err := employeedocument.ParseID(r.PathValue("documentId"))
		if err != nil {
			writeEmployeeDocumentError(w, log, r, err)
			return
		}
		var body archiveEmployeeDocumentRequest
		if !decodeFullBody(w, r, &body) {
			return
		}
		d, err := docs.Commands.Archive(r.Context(), command.ArchiveEmployeeDocumentCommand{
			TenantID: tid, Member: member, ID: id, Reason: body.Reason,
			By: documentAuthor(r.Context()), Actor: query.AuthorityFrom(r.Context()),
		})
		if err != nil {
			writeEmployeeDocumentError(w, log, r, err)
			return
		}
		views, err := docs.Queries.Views(r.Context(), tid, d)
		if err != nil {
			writeEmployeeDocumentError(w, log, r, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, toEmployeeDocumentResponse(views[0]))
	})
}

func handleExportEmployeeDocument(log *slog.Logger, docs app.EmployeeDocuments) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, member, ok := documentMember(w, r)
		if !ok {
			return
		}
		id, err := employeedocument.ParseID(r.PathValue("documentId"))
		if err != nil {
			writeEmployeeDocumentError(w, log, r, err)
			return
		}
		doc, body, err := docs.Queries.Export(r.Context(), tid, query.AuthorityFrom(r.Context()), member, id)
		if err != nil {
			writeEmployeeDocumentError(w, log, r, err)
			return
		}
		defer func() { _ = body.Close() }()
		ext := map[string]string{"application/pdf": "pdf", "image/png": "png", "image/jpeg": "jpg"}[doc.ContentType]
		authn.NoteExport(r.Context(), authn.ExportRecord{Format: ext, Rows: 1, Params: map[string]string{"document_id": string(doc.ID)}})
		w.Header().Set("X-Content-Type-Options", "nosniff")
		tablehttp.Download(w, r, documentFileName(doc.Title, ext), doc.ContentType, body)
	})
}

// documentFileName keeps only [a-z0-9-] of the title, so it is safe in a header.
func documentFileName(title, ext string) string {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	name := strings.Join(words, "-")
	if name == "" {
		name = "document"
	}
	return name + "." + ext
}

func writeEmployeeDocumentError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	switch {
	case errors.Is(err, command.ErrUserNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeUserNotFound, "")
	case errors.Is(err, employeedocument.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeDocumentNotFound, "")
	case errors.Is(err, employeedocument.ErrFileNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeFileNotFound, "")
	case errors.Is(err, employeedocument.ErrFileAttached):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeFileAlreadyAttached, "the file is already attached to a document")
	case errors.Is(err, employeedocument.ErrTooMany):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeTooManyDocuments, "the member already has the most documents they can")
	case httpanswer.WriteInputRefusal(w, err):
	case writeAuthorityError(w, err):
	default:
		log.ErrorContext(r.Context(), "employee document request failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}
