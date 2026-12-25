package query

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

// FileContent is one file and its open bytes; the caller closes Body.
type FileContent struct {
	Body io.ReadCloser
	File FileView
}

// fileContentReadModel reads a file's record and bytes.
type fileContentReadModel interface {
	fileReadModel
	GetContent(ctx context.Context, tenantID tenancy.ID, id file.ID) ([]byte, error)
}

// FileContentHandler opens one file's bytes.
type FileContentHandler struct {
	files fileContentReadModel
}

// NewFileContentHandler wires the handler.
func NewFileContentHandler(files fileContentReadModel) FileContentHandler {
	if files == nil {
		panic("query: NewFileContentHandler files required")
	}
	return FileContentHandler{files: files}
}

// Handle answers the file and its bytes.
func (h FileContentHandler) Handle(ctx context.Context, q GetFileQuery) (FileContent, error) {
	f, err := h.files.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return FileContent{}, fmt.Errorf("file content: %w", err)
	}
	body, err := h.files.GetContent(ctx, q.TenantID, q.ID)
	if err != nil {
		return FileContent{}, fmt.Errorf("file content: %w", err)
	}
	return FileContent{Body: io.NopCloser(bytes.NewReader(body)), File: viewOf(f)}, nil
}
