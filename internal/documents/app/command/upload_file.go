// Package command holds the documents module's writes.
package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

// UploadFileCommand keeps one uploaded file.
type UploadFileCommand struct {
	TenantID     tenancy.ID
	Purpose      file.Purpose
	Raw          []byte
	OriginalName string
	Author       file.Author
}

// UploadFileHandler re-encodes a picture and keeps the file.
type UploadFileHandler struct {
	files     file.Repository
	now       func() time.Time
	idFactory func() file.ID
	// decodes bounds the pictures decoded at once: one at the pixel limit is over 64 MB in memory.
	decodes chan struct{}
}

// NewUploadFileHandler wires the handler.
func NewUploadFileHandler(files file.Repository, now func() time.Time, idFactory func() file.ID) UploadFileHandler {
	if files == nil || now == nil || idFactory == nil {
		panic("command: NewUploadFileHandler files, clock and id factory required")
	}
	return UploadFileHandler{files: files, now: now, idFactory: idFactory, decodes: make(chan struct{}, 2)}
}

// Handle answers the new file's id; file.ErrUnsupportedType, file.ErrTooManyPixels and
// file.ErrTooLarge refuse the upload.
func (h UploadFileHandler) Handle(ctx context.Context, cmd UploadFileCommand) (file.ID, error) {
	rule, known := file.Purposes[cmd.Purpose]
	if !known {
		return "", fmt.Errorf("upload file: %w: unknown purpose", file.ErrInvalid)
	}
	kept, err := h.normalise(ctx, cmd.Raw, rule)
	if err != nil {
		return "", fmt.Errorf("upload file: %w", err)
	}
	f, err := file.New(h.idFactory(), cmd.TenantID, cmd.Purpose, kept, cmd.OriginalName, cmd.Author, h.now())
	if err != nil {
		return "", fmt.Errorf("upload file: %w", err)
	}
	if err := h.files.Add(ctx, f, kept.Bytes); err != nil {
		return "", fmt.Errorf("upload file: record: %w", err)
	}
	return f.ID(), nil
}

// normalise works out what to keep once a decode slot is free.
func (h UploadFileHandler) normalise(ctx context.Context, raw []byte, rule file.PurposeRule) (file.Kept, error) {
	select {
	case h.decodes <- struct{}{}:
	case <-ctx.Done():
		return file.Kept{}, ctx.Err()
	}
	defer func() { <-h.decodes }()
	return file.Normalise(raw, rule)
}
