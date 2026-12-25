// Package command holds the documents module's writes.
package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

// objectPutter writes one object under a key that holds nothing yet.
type objectPutter interface {
	Put(ctx context.Context, key string, body []byte, contentType string) error
}

// UploadFileCommand keeps one uploaded file.
type UploadFileCommand struct {
	TenantID     tenancy.ID
	Purpose      file.Purpose
	Raw          []byte
	OriginalName string
	Author       file.Author
}

// UploadFileHandler re-encodes the image, stores its bytes and then records it: a record never
// points at bytes that are not there; bytes whose record failed stay unreferenced in the store.
type UploadFileHandler struct {
	files     file.Repository
	store     objectPutter
	now       func() time.Time
	idFactory func() file.ID
	// decodes bounds the pictures decoded at once: one at the pixel limit is over 64 MB in memory.
	decodes chan struct{}
}

// NewUploadFileHandler wires the handler.
func NewUploadFileHandler(files file.Repository, store objectPutter, now func() time.Time, idFactory func() file.ID) UploadFileHandler {
	if files == nil || store == nil || now == nil || idFactory == nil {
		panic("command: NewUploadFileHandler files, store, clock and id factory required")
	}
	return UploadFileHandler{files: files, store: store, now: now, idFactory: idFactory, decodes: make(chan struct{}, 2)}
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
	if err := h.store.Put(ctx, f.ObjectKey(), kept.Bytes, kept.ContentType); err != nil {
		return "", fmt.Errorf("upload file: store: %w", err)
	}
	if err := h.files.Add(ctx, f); err != nil {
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
