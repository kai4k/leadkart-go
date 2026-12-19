// Package command holds the documents module's writes.
package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// objectPutter writes one object under a key that holds nothing yet.
type objectPutter interface {
	Put(ctx context.Context, key string, body []byte, contentType string) error
}

// maxDecodes bounds the pictures decoded at once.
const maxDecodes = 2

// UploadFileCommand keeps one uploaded letterhead image.
type UploadFileCommand struct {
	TenantID     tenant.ID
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
	// decodes holds a slot for each picture being decoded: one at the pixel limit is over 64 MB in memory.
	decodes chan struct{}
}

// NewUploadFileHandler wires the handler.
func NewUploadFileHandler(files file.Repository, store objectPutter, now func() time.Time, idFactory func() file.ID) UploadFileHandler {
	if files == nil || store == nil || now == nil || idFactory == nil {
		panic("command: NewUploadFileHandler files, store, clock and id factory required")
	}
	return UploadFileHandler{files: files, store: store, now: now, idFactory: idFactory, decodes: make(chan struct{}, maxDecodes)}
}

// Handle answers the new file's id; file.ErrUnsupportedType, file.ErrTooManyPixels and
// file.ErrTooLarge refuse the picture.
func (h UploadFileHandler) Handle(ctx context.Context, cmd UploadFileCommand) (file.ID, error) {
	kept, width, height, err := h.normalise(ctx, cmd.Raw)
	if err != nil {
		return "", fmt.Errorf("upload file: %w", err)
	}
	f, err := file.New(h.idFactory(), cmd.TenantID, cmd.Purpose, kept, width, height, cmd.OriginalName, cmd.Author, h.now())
	if err != nil {
		return "", fmt.Errorf("upload file: %w", err)
	}
	if err := h.store.Put(ctx, f.ObjectKey(), kept, file.ContentType); err != nil {
		return "", fmt.Errorf("upload file: store: %w", err)
	}
	if err := h.files.Add(ctx, f); err != nil {
		return "", fmt.Errorf("upload file: record: %w", err)
	}
	return f.ID(), nil
}

// normalise re-encodes the picture once a decode slot is free.
func (h UploadFileHandler) normalise(ctx context.Context, raw []byte) ([]byte, int, int, error) {
	select {
	case h.decodes <- struct{}{}:
	case <-ctx.Done():
		return nil, 0, 0, ctx.Err()
	}
	defer func() { <-h.decodes }()
	return file.Normalise(raw)
}
