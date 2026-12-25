package bridges

import (
	"context"
	"io"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

// EmployeeFiles gives identity the stored files behind members' documents, through the documents
// queries.
type EmployeeFiles struct {
	Files  documentsquery.FileInfoHandler
	Opened documentsquery.FileContentHandler
}

// Info says what the file is.
func (b EmployeeFiles) Info(ctx context.Context, tenantID tenancy.ID, id string) (employeedocument.File, error) {
	info, err := b.Files.Handle(ctx, documentsquery.FileInfoQuery{TenantID: tenantID, ID: file.ID(id)})
	if err != nil {
		return employeedocument.File{}, err
	}
	return employeedocument.File{Purpose: info.Purpose, ContentType: info.ContentType, SizeBytes: info.SizeBytes, Found: info.Found}, nil
}

// Content opens the file's bytes.
func (b EmployeeFiles) Content(ctx context.Context, tenantID tenancy.ID, id string) (io.ReadCloser, error) {
	c, err := b.Opened.Handle(ctx, documentsquery.GetFileQuery{TenantID: tenantID, ID: file.ID(id)})
	if err != nil {
		return nil, err
	}
	return c.Body, nil
}
