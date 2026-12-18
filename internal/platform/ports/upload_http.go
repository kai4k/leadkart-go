package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// The bulk contact upload's own error codes.
const (
	ErrCodeUploadNotFound  = "upload_not_found"
	ErrCodeInvalidUploadID = "invalid_upload_id"
	ErrCodeAlreadyApproved = "already_approved"
	ErrCodeUploadNotYours  = "upload_not_yours"
	uploadsPath            = "/api/v1/platform/contact-uploads"
	contactsBulkPath       = "/api/v1/platform/unverified-contacts/bulk"
)

// ContactUploadStateCountsDto are an upload's contacts by state.
type ContactUploadStateCountsDto struct {
	New      int `json:"new"`
	InCall   int `json:"in_call"`
	Busy     int `json:"busy"`
	Verified int `json:"verified"`
	Rejected int `json:"rejected"`
}

// ContactUploadApprovalDto is an upload's approval; approved_count (the contacts verified at or after the approval) is answered with the upload itself, never on the list.
type ContactUploadApprovalDto struct {
	Tier               string    `json:"tier"`
	SaleLimit          *int      `json:"sale_limit"`
	PriceOverridePaisa *int64    `json:"price_override_paisa"`
	Reason             string    `json:"reason"`
	By                 string    `json:"by"`
	At                 time.Time `json:"at"`
	ApprovedCount      *int      `json:"approved_count,omitzero"`
}

// ContactUploadDto is one bulk upload of contacts. state is open (no approval), approving (approved, contacts still queued that the
// approval will verify) or approved.
type ContactUploadDto struct {
	ID                     string                       `json:"id"`
	FileName               string                       `json:"file_name"`
	Rows                   int                          `json:"rows"`
	Created                int                          `json:"created"`
	UploadedByMembershipID string                       `json:"uploaded_by_membership_id"`
	UploadedAt             time.Time                    `json:"uploaded_at"`
	State                  string                       `json:"state"`
	StateCounts            *ContactUploadStateCountsDto `json:"state_counts,omitzero"`
	Approval               *ContactUploadApprovalDto    `json:"approval"`
}

// ListContactUploadsResponse is the page of uploads.
type ListContactUploadsResponse struct {
	Items      []ContactUploadDto `json:"items"`
	HasMore    bool               `json:"has_more"`
	NextCursor string             `json:"next_cursor,omitzero"`
	Sort       string             `json:"sort"`
}

// ApproveUploadRequest is the POST .../approvals body: what the upload's open contacts are verified with, and why.
type ApproveUploadRequest struct {
	Tier               string `json:"tier"`
	SaleLimit          *int   `json:"sale_limit,omitzero"`
	PriceOverridePaisa *int64 `json:"price_override_paisa,omitzero"`
	Reason             string `json:"reason"`
}

func uploadDtoOf(v query.UploadView) ContactUploadDto {
	d := ContactUploadDto{
		ID: v.ID, FileName: v.FileName, Rows: v.Rows, Created: v.Created, UploadedByMembershipID: v.UploadedBy, UploadedAt: v.UploadedAt, State: v.State,
	}
	if c := v.StateCounts; c != nil {
		d.StateCounts = &ContactUploadStateCountsDto{New: c.New, InCall: c.InCall, Busy: c.Busy, Verified: c.Verified, Rejected: c.Rejected}
	}
	if a := v.Approval; a != nil {
		d.Approval = &ContactUploadApprovalDto{Tier: a.Tier, SaleLimit: a.SaleLimit, PriceOverridePaisa: a.PriceOverridePaisa, Reason: a.Reason, By: a.By, At: a.At}
		if v.StateCounts != nil {
			d.Approval.ApprovedCount = &a.ApprovedCount
		}
	}
	return d
}

// AddUploadRoutes registers the console's bulk contact upload: the chunked import (a strict bulk kind over the platform company's
// bulk budget, so a budget is required), the uploads and the approval of one. Every route is the staff console's, gated as the
// contacts are and refused inside a company's scope.
func AddUploadRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, budget bulkimporthttp.Limiter, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	if budget == nil {
		panic("platform ports: AddUploadRoutes budget required")
	}
	gate := authn.RequirePlatformGate(verifier, stampValidator)(permission.IdentityPermissions.PlatformUnverifiedContacts.Manage)
	mux.Handle("POST /api/v1/platform/unverified-contacts/bulk", authn.RejectTenantScope(gate(handleImportContacts(log, a, budget))))
	mux.Handle("GET /api/v1/platform/contact-uploads", authn.RejectTenantScope(gate(handleListUploads(log, a))))
	mux.Handle("GET /api/v1/platform/contact-uploads/{id}", authn.RejectTenantScope(gate(handleGetUpload(log, a))))
	mux.Handle("POST /api/v1/platform/contact-uploads/{id}/approvals", authn.RejectTenantScope(gate(handleApproveUpload(log, a))))
}

// BulkRoutes are the bulk import routes this module serves: cmd/api composes every module's into the idempotency middleware's
// oversize answer.
func BulkRoutes() []bulkimporthttp.Route {
	return []bulkimporthttp.Route{{Kind: bulkimport.KindPlatformContacts, Path: contactsBulkPath}}
}

// handleImportContacts is POST /platform/unverified-contacts/bulk: one chunk (at most bulkimport.MaxRows rows) of a contact upload.
// The body is the shared bulk-import request; a dry run answers 200 with every row's verdict and writes nothing, a commit answers 200
// with the verdicts (and the new contacts' ids) or 422 import_chunk_refused with the verdicts and nothing written. A commit must
// carry X-Command-Id (400 command_id_required). The uploaded contacts arrive unverified.
func handleImportContacts(log *slog.Logger, a app.Application, budget bulkimporthttp.Limiter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, ok := authn.ImportCaller(r.Context())
		membershipID, mok := membershipIDFromCtx(r)
		if !ok || !mok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		req, ok := bulkimporthttp.Decode[command.ImportContactRow](w, r)
		if !ok {
			return
		}
		commandID := bulkimporthttp.CommandIDOf(r)
		err := bulkimporthttp.Admit(budget, tid, bulkimport.Start{Actor: actor, DryRun: req.DryRun, CommandID: commandID})
		var res command.ImportContactsResult
		if err == nil {
			res, err = a.Commands.ImportContacts.Handle(r.Context(), command.ImportContactsCommand{
				By: unverifiedcontact.MembershipID(membershipID), Request: req, CommandID: commandID,
			})
		}
		if err != nil {
			if writeUploadFault(w, err) {
				return
			}
			if bulkimporthttp.WriteError(w, err) {
				return
			}
			log.ErrorContext(r.Context(), "import contacts failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		bulkimporthttp.WriteResults(w, res.Results)
	})
}

// handleListUploads pages the uploads, newest first by default.
func handleListUploads(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		sort, err := contactUploadsSpec.ParseSortQuery(q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		cursor, err := pagination.DecodeBound(q.Get("cursor"), query.UploadsCursorBind, sort.Sort.String(), sort.Kind)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		pageSize, ok := parsePageSize(w, r)
		if !ok {
			return
		}
		page, err := a.Queries.ListUploads.Handle(r.Context(), query.ListUploadsQuery{Sort: sort.Sort, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		out := ListContactUploadsResponse{Items: make([]ContactUploadDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: sort.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, uploadDtoOf(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// readUpload answers one upload as GET does.
func readUpload(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, id string) {
	v, err := a.Queries.GetUpload.Handle(r.Context(), contactupload.ID(id))
	switch {
	case errors.Is(err, query.ErrUploadNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeUploadNotFound, "")
	case err != nil:
		log.ErrorContext(r.Context(), "read upload failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	default:
		httpanswer.WriteJSON(w, http.StatusOK, uploadDtoOf(v))
	}
}

func handleGetUpload(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePathUUID(w, r, "id", ErrCodeInvalidUploadID)
		if !ok {
			return
		}
		readUpload(w, r, log, a, id)
	})
}

// handleApproveUpload is POST /platform/contact-uploads/{id}/approvals: the upload's one approval. It answers 200 with the upload
// as GET reads it (state approving: the contacts are verified by the worker, one by one); a second approval is 409 already_approved.
func handleApproveUpload(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePathUUID(w, r, "id", ErrCodeInvalidUploadID)
		if !ok {
			return
		}
		var req ApproveUploadRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		membershipID, ok := membershipIDFromCtx(r)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		err := a.Commands.ApproveUpload.Handle(r.Context(), command.ApproveUploadCommand{
			UploadID: contactupload.ID(id), Tier: platformlead.Tier(req.Tier), SaleLimit: req.SaleLimit, PriceOverridePaisa: req.PriceOverridePaisa,
			Reason: req.Reason, By: unverifiedcontact.MembershipID(membershipID),
		})
		if err != nil {
			uploadFault(w, r, log, "approve upload", err)
			return
		}
		readUpload(w, r, log, a, id)
	})
}

// writeUploadFault answers a failed upload command with the answer its error maps to; false for an error it does not know.
func writeUploadFault(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, contactupload.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeUploadNotFound, "")
	case errors.Is(err, contactupload.ErrAlreadyApproved):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeAlreadyApproved, "this upload was approved already")
	case errors.Is(err, contactupload.ErrNotUploader):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeUploadNotYours, "this upload was started by another staff member; start your own")
	case errors.Is(err, contactupload.ErrExists):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeWriteConflict, "another chunk of this upload was being written; send the chunk again")
	case errors.Is(err, contactupload.ErrInvalid), errors.Is(err, platformlead.ErrInvalid):
		// a field staff typed (reason, tier, limit, price) is a field refusal
		if !httpanswer.WriteInputRefusal(w, err) {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, httpanswer.ErrCodeValidationFailed, err.Error())
		}
	default:
		return false
	}
	return true
}

func uploadFault(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	if writeUploadFault(w, err) {
		return
	}
	log.ErrorContext(r.Context(), what+" failed", "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
}
