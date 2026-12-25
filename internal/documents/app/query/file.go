// Package query holds the documents module's reads.
package query

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

// FileView is one uploaded file's metadata.
type FileView struct {
	ID          file.ID
	Purpose     file.Purpose
	ContentType string
	SizeBytes   int64
	Width       int
	Height      int
	SHA256      string
	CreatedAt   time.Time
}

func viewOf(f *file.File) FileView {
	return FileView{
		ID: f.ID(), Purpose: f.Purpose(), ContentType: f.ContentType(), SizeBytes: f.SizeBytes(),
		Width: f.Width(), Height: f.Height(), SHA256: hex.EncodeToString(f.SHA256()), CreatedAt: f.CreatedAt(),
	}
}

// fileReadModel reads the file records; a file the company lacks is file.ErrNotFound.
type fileReadModel interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id file.ID) (*file.File, error)
}

// GetFileQuery names one file of a company.
type GetFileQuery struct {
	TenantID tenancy.ID
	ID       file.ID
}

// GetFileHandler reads one file's metadata (file.ErrNotFound).
type GetFileHandler struct{ files fileReadModel }

// NewGetFileHandler wires the handler.
func NewGetFileHandler(files fileReadModel) GetFileHandler {
	if files == nil {
		panic("query: NewGetFileHandler files required")
	}
	return GetFileHandler{files: files}
}

// Handle answers the file's view.
func (h GetFileHandler) Handle(ctx context.Context, q GetFileQuery) (FileView, error) {
	f, err := h.files.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return FileView{}, fmt.Errorf("get file: %w", err)
	}
	return viewOf(f), nil
}

// FileInfoQuery asks what a file id is, for another module's choice of it.
type FileInfoQuery struct {
	TenantID tenancy.ID
	ID       file.ID
}

// FileInfo is the answer; Found is false when the company has no such file.
type FileInfo struct {
	Purpose     string
	ContentType string
	SizeBytes   int64
	Found       bool
}

// FileInfoHandler answers [FileInfo].
type FileInfoHandler struct{ files fileReadModel }

// NewFileInfoHandler wires the handler.
func NewFileInfoHandler(files fileReadModel) FileInfoHandler {
	if files == nil {
		panic("query: NewFileInfoHandler files required")
	}
	return FileInfoHandler{files: files}
}

// Handle answers the purpose of the company's file.
func (h FileInfoHandler) Handle(ctx context.Context, q FileInfoQuery) (FileInfo, error) {
	f, err := h.files.GetByID(ctx, q.TenantID, q.ID)
	if errors.Is(err, file.ErrNotFound) {
		return FileInfo{}, nil
	}
	if err != nil {
		return FileInfo{}, fmt.Errorf("file info: %w", err)
	}
	return FileInfo{Purpose: string(f.Purpose()), ContentType: f.ContentType(), SizeBytes: f.SizeBytes(), Found: true}, nil
}
