package query

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

type employeeDocumentReads interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id employeedocument.ID) (*employeedocument.Document, error)
	ListByMember(ctx context.Context, tenantID tenancy.ID, member memberid.ID, archived bool, beforeAt time.Time, afterID employeedocument.ID, limit int) ([]*employeedocument.Document, error)
}

type employeeDocumentReach interface {
	Reaches(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, id memberid.ID, now time.Time) (bool, error)
}

// employeeFileContent opens a stored file's bytes (bound to the documents module by the host).
type employeeFileContent interface {
	Content(ctx context.Context, tenantID tenancy.ID, fileID string) (io.ReadCloser, error)
}

// EmployeeDocumentView is one document with the uploader's name ("" for LeadKart staff).
type EmployeeDocumentView struct {
	employeedocument.State
	UploadedByName string
}

// EmployeeDocumentQueries reads members' documents.
type EmployeeDocumentQueries struct {
	documents employeeDocumentReads
	reach     employeeDocumentReach
	names     MemberNameReader
	files     employeeFileContent
	now       func() time.Time
}

// NewEmployeeDocumentQueries wires the queries.
func NewEmployeeDocumentQueries(documents employeeDocumentReads, reach employeeDocumentReach, names MemberNameReader, files employeeFileContent, now func() time.Time) EmployeeDocumentQueries {
	if documents == nil || reach == nil || names == nil || files == nil || now == nil {
		panic("query: NewEmployeeDocumentQueries documents, reach, names, files and now required")
	}
	return EmployeeDocumentQueries{documents: documents, reach: reach, names: names, files: files, now: now}
}

// List answers one page of the member's active or archived documents, newest first, starting after the
// cursor's document; found is false when the member is out of reach.
func (h EmployeeDocumentQueries) List(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, member memberid.ID, archived bool, after pagination.Cursor) (pagination.Page[EmployeeDocumentView], bool, error) {
	var none pagination.Page[EmployeeDocumentView]
	found, err := h.reach.Reaches(ctx, tenantID, actor, member, h.now())
	if err != nil || !found {
		return none, false, err
	}
	docs, err := h.documents.ListByMember(ctx, tenantID, member, archived, after.SortValue, employeedocument.ID(after.ID), pagination.MaxPageSize+1)
	if err != nil {
		return none, false, fmt.Errorf("list employee documents: %w", err)
	}
	views, err := h.Views(ctx, tenantID, docs...)
	if err != nil {
		return none, false, err
	}
	page, err := pagination.BuildPage(views, pagination.MaxPageSize, pagination.BindTenant(pagination.ListIdentityEmployeeDocuments, tenantID), func(v EmployeeDocumentView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.UploadedAt, ID: string(v.ID)}
	})
	return page, err == nil, err
}

// Views names the uploaders of the documents.
func (h EmployeeDocumentQueries) Views(ctx context.Context, tenantID tenancy.ID, docs ...*employeedocument.Document) ([]EmployeeDocumentView, error) {
	views := make([]EmployeeDocumentView, len(docs))
	var uploaders []memberid.ID
	for i, d := range docs {
		views[i].State = d.State()
		if id := views[i].UploadedBy.MembershipID; id != "" && !slices.Contains(uploaders, id) {
			uploaders = append(uploaders, id)
		}
	}
	if len(uploaders) == 0 {
		return views, nil
	}
	names, err := h.names.NamesOf(ctx, tenantID, uploaders)
	if err != nil {
		return nil, fmt.Errorf("employee document names: %w", err)
	}
	for i := range views {
		for _, n := range names {
			if n.ID == views[i].UploadedBy.MembershipID.String() {
				views[i].UploadedByName = n.DisplayName
			}
		}
	}
	return views, nil
}

// Export opens the member's document; the caller closes the body. A document out of reach is
// employeedocument.ErrNotFound.
func (h EmployeeDocumentQueries) Export(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, member memberid.ID, id employeedocument.ID) (employeedocument.State, io.ReadCloser, error) {
	var none employeedocument.State
	found, err := h.reach.Reaches(ctx, tenantID, actor, member, h.now())
	if err != nil {
		return none, nil, err
	}
	if !found {
		return none, nil, employeedocument.ErrNotFound
	}
	d, err := h.documents.GetByID(ctx, tenantID, id)
	if err != nil {
		return none, nil, err
	}
	s := d.State()
	if s.Member != member {
		return none, nil, employeedocument.ErrNotFound
	}
	body, err := h.files.Content(ctx, tenantID, s.FileID)
	if err != nil {
		return none, nil, fmt.Errorf("employee document content: %w", err)
	}
	return s, body, nil
}
