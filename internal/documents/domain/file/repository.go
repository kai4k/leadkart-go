package file

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Repository stores files. A file is added once and never changed.
//
// arch-test:append-only table=documents.files — a picture is never edited; a new upload is a new file, and the application role holds no UPDATE or DELETE on the table.
type Repository interface {
	Add(ctx context.Context, f *File, content []byte) error
	// GetContent answers the file's bytes, or ErrNotFound.
	GetContent(ctx context.Context, tenantID tenancy.ID, id ID) ([]byte, error)
	// GetByID answers ErrNotFound when the company has no such file.
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*File, error)
}
