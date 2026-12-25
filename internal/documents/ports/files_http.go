package ports

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strconv"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

// UploadRoute is the one route whose body may be larger than the public chain's 1 MiB cap: a picture
// of [file.MaxBytes] plus the multipart envelope around it, [UploadBodyLimit].
const (
	UploadRoute     = "POST /api/v1/files"
	UploadBodyLimit = file.MaxBytes + 64<<10
)

// EmployeeUploadRoute uploads an employee document, the other route over the chain's cap.
const (
	EmployeeUploadRoute     = "POST /api/v1/files/employee-documents"
	EmployeeUploadBodyLimit = file.EmployeeMaxBytes + 64<<10
)

const (
	pictureTooLarge  = "the picture is larger than 1 MB"
	documentTooLarge = "the file is larger than 5 MB"
)

// AnswerOversized writes the 413 of an upload that the chain refuses before the handler (a request
// with X-Command-Id over its route's body limit) and reports true; false for any other route.
func AnswerOversized(w http.ResponseWriter, r *http.Request) bool {
	switch r.Method + " " + r.URL.Path {
	case UploadRoute:
		tooLarge(w, pictureTooLarge)
	case EmployeeUploadRoute:
		tooLarge(w, documentTooLarge)
	default:
		return false
	}
	return true
}

// fileErrors is the field and code of each way an uploaded file is refused with 422.
var fileErrors = []struct {
	err  error
	code string
}{
	{file.ErrUnsupportedType, "unsupported_type"},
	{file.ErrTooManyPixels, "too_many_pixels"},
	{file.ErrInvalid, "invalid"},
}

func fieldRefused(w http.ResponseWriter, field, code string) {
	httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, map[string][]string{field: {code}})
}

func tooLarge(w http.ResponseWriter, detail string) {
	httpanswer.WriteProblem(w, http.StatusRequestEntityTooLarge, ErrCodeFileTooLarge, detail)
}

// writeFileError answers the refusals of the file handlers; anything else is logged and answers 500.
func writeFileError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, file.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeFileNotFound, "")
		return
	case errors.Is(err, file.ErrTooLarge):
		detail := pictureTooLarge
		if r.Method+" "+r.URL.Path == EmployeeUploadRoute {
			detail = documentTooLarge
		}
		tooLarge(w, detail)
		return
	}
	for _, f := range fileErrors {
		if errors.Is(err, f.err) {
			fieldRefused(w, "file", f.code)
			return
		}
	}
	log.ErrorContext(r.Context(), "documents file request failed", "error", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
}

// readUpload reads the multipart body: the purpose field and the file part. It answers the refusal
// itself and reports false.
func readUpload(w http.ResponseWriter, r *http.Request, limit int64, oversize string) (command.UploadFileCommand, bool) {
	var cmd command.UploadFileCommand
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	form, err := readForm(r, limit)
	if err != nil {
		var over *http.MaxBytesError
		if errors.As(err, &over) {
			tooLarge(w, oversize)
			return cmd, false
		}
		fieldRefused(w, "file", "required")
		return cmd, false
	}
	defer func() { _ = form.RemoveAll() }()
	if v := form.Value["purpose"]; len(v) > 0 {
		cmd.Purpose = file.Purpose(v[0])
	}
	headers := form.File["file"]
	if len(headers) == 0 {
		fieldRefused(w, "file", "required")
		return cmd, false
	}
	cmd.OriginalName = headers[0].Filename
	if cmd.Raw, err = readPart(headers[0]); err != nil {
		fieldRefused(w, "file", "invalid")
		return cmd, false
	}
	return cmd, true
}

// readForm reads the whole form; the caller has capped the body.
func readForm(r *http.Request, limit int64) (*multipart.Form, error) {
	parts, err := r.MultipartReader()
	if err != nil {
		return nil, fmt.Errorf("multipart body: %w", err)
	}
	form, err := parts.ReadForm(limit)
	if err != nil {
		return nil, fmt.Errorf("multipart form: %w", err)
	}
	return form, nil
}

func readPart(header *multipart.FileHeader) ([]byte, error) {
	part, err := header.Open()
	if err != nil {
		return nil, fmt.Errorf("open part: %w", err)
	}
	defer func() { _ = part.Close() }()
	raw, err := io.ReadAll(part)
	if err != nil {
		return nil, fmt.Errorf("read part: %w", err)
	}
	return raw, nil
}

// handleUploadFile takes a letterhead picture, named by the purpose field.
func handleUploadFile(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cmd, ok := readUpload(w, r, UploadBodyLimit, pictureTooLarge)
		if !ok {
			return
		}
		rule, known := file.Purposes[cmd.Purpose]
		switch {
		case !known:
			fieldRefused(w, "purpose", "invalid")
		case cmd.Purpose == file.PurposeEmployee:
			fieldRefused(w, "purpose", "use_employee_document_upload")
		case !authn.Satisfies(r.Context(), rule.WritePermission):
			httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "")
		default:
			keepUpload(w, r, log, a, cmd)
		}
	})
}

// handleUploadEmployeeDocument takes an employee document; the gate holds its write permission.
func handleUploadEmployeeDocument(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cmd, ok := readUpload(w, r, EmployeeUploadBodyLimit, documentTooLarge)
		if !ok {
			return
		}
		cmd.Purpose = file.PurposeEmployee
		keepUpload(w, r, log, a, cmd)
	})
}

// keepUpload keeps the file for the effective company under the caller's name.
func keepUpload(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, cmd command.UploadFileCommand) {
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	actor, actorOK := authn.ImportActor(r.Context())
	if !ok || !actorOK {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
		return
	}
	cmd.TenantID = tenancy.ID(effTenant)
	cmd.Author = authorOf(actor)
	id, err := a.Commands.UploadFile.Handle(r.Context(), cmd)
	if err != nil {
		writeFileError(w, r, log, err)
		return
	}
	httpanswer.WriteJSON(w, http.StatusCreated, CreatedDto{ID: string(id)})
}

// fileQuery names the path's file in the effective company; it answers the refusal itself.
func fileQuery(w http.ResponseWriter, r *http.Request) (query.GetFileQuery, bool) {
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
		return query.GetFileQuery{}, false
	}
	id, ok := httpanswer.PathID(w, r, "fileId")
	if !ok {
		return query.GetFileQuery{}, false
	}
	return query.GetFileQuery{TenantID: tenancy.ID(effTenant), ID: file.ID(id)}, true
}

// mayRead answers 404 for a file these routes do not serve, and 403 when the caller lacks the read
// permission of its purpose.
func mayRead(w http.ResponseWriter, r *http.Request, purpose file.Purpose) bool {
	rule := file.Purposes[purpose]
	if !rule.Served {
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeFileNotFound, "")
		return false
	}
	if authn.Satisfies(r.Context(), rule.ReadPermission) {
		return true
	}
	httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "")
	return false
}

func handleGetFile(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, ok := fileQuery(w, r)
		if !ok {
			return
		}
		v, err := a.Queries.GetFile.Handle(r.Context(), q)
		if err != nil {
			writeFileError(w, r, log, err)
			return
		}
		if !mayRead(w, r, v.Purpose) {
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, FileDto{
			ID: string(v.ID), Purpose: string(v.Purpose), ContentType: v.ContentType, SizeBytes: v.SizeBytes,
			Width: v.Width, Height: v.Height, SHA256: v.SHA256, CreatedAt: v.CreatedAt,
		})
	})
}

func handleGetFileContent(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, ok := fileQuery(w, r)
		if !ok {
			return
		}
		content, err := a.Queries.FileContent.Handle(r.Context(), q)
		if err != nil {
			writeFileError(w, r, log, err)
			return
		}
		body, v := content.Body, content.File
		defer func() { _ = body.Close() }()
		if !mayRead(w, r, v.Purpose) {
			return
		}
		w.Header().Set("Content-Type", v.ContentType)
		w.Header().Set("Content-Length", strconv.FormatInt(v.SizeBytes, 10))
		w.Header().Set("Cache-Control", "private, max-age=0")
		if _, err := io.Copy(w, body); err != nil {
			log.WarnContext(r.Context(), "documents file content not delivered", "error", err)
		}
	})
}
