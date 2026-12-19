package query

import (
	"context"
	"fmt"
	"io"
)

// objectGetter opens one stored object.
type objectGetter interface {
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
}

// FileContent is one file and its open bytes; the caller closes Body.
type FileContent struct {
	Body io.ReadCloser
	File FileView
}

// FileContentHandler opens one file's bytes.
type FileContentHandler struct {
	files fileReadModel
	store objectGetter
}

// NewFileContentHandler wires the handler.
func NewFileContentHandler(files fileReadModel, store objectGetter) FileContentHandler {
	if files == nil || store == nil {
		panic("query: NewFileContentHandler files and store required")
	}
	return FileContentHandler{files: files, store: store}
}

// Handle answers the file and its bytes.
func (h FileContentHandler) Handle(ctx context.Context, q GetFileQuery) (FileContent, error) {
	f, err := h.files.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return FileContent{}, fmt.Errorf("file content: %w", err)
	}
	body, _, err := h.store.Get(ctx, f.ObjectKey())
	if err != nil {
		return FileContent{}, fmt.Errorf("file content: %w", err)
	}
	return FileContent{Body: body, File: viewOf(f)}, nil
}
