package app

import (
	"context"
	"io"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

// EmployeeFiles is what identity needs of the stored files.
type EmployeeFiles interface {
	Info(ctx context.Context, tenantID tenancy.ID, fileID string) (employeedocument.File, error)
	Content(ctx context.Context, tenantID tenancy.ID, fileID string) (io.ReadCloser, error)
}

// EmployeeDocuments is the members' documents surface. It stands apart from [Application] because it
// needs the documents module's files, which only the API host wires.
type EmployeeDocuments struct {
	Commands command.EmployeeDocumentCommands
	Queries  query.EmployeeDocumentQueries
}
