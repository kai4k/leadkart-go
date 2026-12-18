package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
)

// SortUploadedAt is the sort key of the uploads list (its OpenAPI enum values are "uploaded_at:desc" and "uploaded_at:asc").
const SortUploadedAt = "uploaded_at"

// The states of an upload, derived from its approval and its contacts: no approval is open; an approval while contacts it will verify
// remain (new, in call, busy, not marked do-not-contact) is approving; none left is approved.
const (
	UploadOpen      = "open"
	UploadApproving = "approving"
	UploadApproved  = "approved"
)

// UploadsCursorBind is what the uploads list's cursors are bound to besides the sort: the list's key (the list is the platform's, no tenant),
// so a cursor of another list is refused (invalid_cursor).
const UploadsCursorBind = "platform.contact_uploads"

// UploadRecord is what the reader reads of one upload: the log and approval, and its contacts by state.
type UploadRecord struct {
	Upload contactupload.Snapshot
	// StateCounts are the upload's contacts by state (new, in_call, busy, verified, rejected); a state with none is absent.
	StateCounts map[string]int
	// Pending is how many of its contacts an approval would still verify: open and not marked do-not-contact.
	Pending int
	// Counted tells the contacts were counted (a single upload); the list answers only State from a probe, never the counts.
	Counted bool
	// ApprovedCount is the contacts the approval verified: verified at or after it, not by a call before it.
	ApprovedCount int
}

// UploadView is an upload as the console shows it.
type UploadView struct {
	ID         string
	FileName   string
	Rows       int
	Created    int
	UploadedBy string
	UploadedAt time.Time
	State      string
	// StateCounts names the five states; nil on the list, which never counts an upload's contacts.
	StateCounts *UploadStateCounts
	Approval    *UploadApprovalView
}

// UploadStateCounts are an upload's contacts by state.
type UploadStateCounts struct{ New, InCall, Busy, Verified, Rejected int }

// UploadApprovalView is the approval of an upload. ApprovedCount is read from the contacts (verified at or after the approval), never
// counted as the approval runs; zero on the list.
type UploadApprovalView struct {
	Tier               string
	SaleLimit          *int
	PriceOverridePaisa *int64
	Reason             string
	By                 string
	At                 time.Time
	ApprovedCount      int
}

// UploadReader is the read side of the uploads, declared with its consumer.
type UploadReader interface {
	// GetUpload answers one upload or [contactupload.ErrNotFound].
	GetUpload(ctx context.Context, id contactupload.ID) (UploadRecord, error)
	// ListUploads answers up to limit uploads in the sort after the cursor.
	ListUploads(ctx context.Context, sort listquery.Sort, cursor pagination.Cursor, limit int) ([]UploadRecord, error)
}

// ListUploadsQuery is one page request of the uploads.
type ListUploadsQuery struct {
	Sort     listquery.Sort
	Cursor   pagination.Cursor
	PageSize int
}

// ListUploadsHandler pages the uploads.
type ListUploadsHandler struct{ reader UploadReader }

// NewListUploadsHandler wires the handler.
func NewListUploadsHandler(reader UploadReader) ListUploadsHandler {
	return ListUploadsHandler{reader: reader}
}

// Handle answers one page; the cursor of its last row stands on the time it was uploaded at.
func (h ListUploadsHandler) Handle(ctx context.Context, q ListUploadsQuery) (pagination.Page[UploadView], error) {
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.reader.ListUploads(ctx, q.Sort, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[UploadView]{}, fmt.Errorf("list uploads: %w", err)
	}
	views := make([]UploadView, len(rows))
	for i, r := range rows {
		views[i] = uploadViewOf(r)
	}
	return pagination.BuildPage(views, size, func(v UploadView) pagination.Cursor {
		return pagination.Cursor{Key: q.Sort.String(), SortValue: v.UploadedAt, ID: v.ID, Bind: UploadsCursorBind}
	})
}

// GetUploadHandler answers one upload.
type GetUploadHandler struct{ reader UploadReader }

// NewGetUploadHandler wires the handler.
func NewGetUploadHandler(reader UploadReader) GetUploadHandler {
	return GetUploadHandler{reader: reader}
}

// ErrUploadNotFound is returned when no such upload exists.
var ErrUploadNotFound = errors.New("query: upload not found")

// Handle answers the upload, or [ErrUploadNotFound].
func (h GetUploadHandler) Handle(ctx context.Context, id contactupload.ID) (UploadView, error) {
	r, err := h.reader.GetUpload(ctx, id)
	if errors.Is(err, contactupload.ErrNotFound) {
		return UploadView{}, ErrUploadNotFound
	}
	if err != nil {
		return UploadView{}, fmt.Errorf("get upload: %w", err)
	}
	return uploadViewOf(r), nil
}

func uploadViewOf(r UploadRecord) UploadView {
	s := r.Upload
	c := r.StateCounts
	v := UploadView{
		ID: s.ID.String(), FileName: s.FileName, Rows: s.Rows, Created: s.Created, UploadedBy: s.UploadedBy.String(), UploadedAt: s.UploadedAt,
		State: UploadOpen,
	}
	if r.Counted {
		v.StateCounts = &UploadStateCounts{New: c["new"], InCall: c["in_call"], Busy: c["busy"], Verified: c["verified"], Rejected: c["rejected"]}
	}
	if a := s.Approval; a != nil {
		v.Approval = &UploadApprovalView{
			Tier: string(a.Tier), SaleLimit: a.SaleLimit, PriceOverridePaisa: a.PriceOverridePaisa, Reason: a.Reason, By: a.By.String(), At: a.At,
			ApprovedCount: r.ApprovedCount,
		}
		v.State = UploadApproved
		if r.Pending > 0 {
			v.State = UploadApproving
		}
	}
	return v
}
