package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

// ErrForbidden refuses a requester who no longer holds what the export needs.
var ErrForbidden = errors.New("exports: permission to download this export is gone")

// ObjectReader opens a built file.
type ObjectReader interface {
	// Get opens the object of key and tells its size (objectstore.ErrObjectNotFound).
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
}

// OpenExportFileQuery asks for a request's file as one member.
type OpenExportFileQuery struct {
	GetExportQuery
	// Can reports whether the caller holds a permission now.
	Can func(permission string) bool
}

// ExportFile is a built file, open for reading; the caller closes Body.
type ExportFile struct {
	Body     io.ReadCloser
	FileName string
	Format   string
	// Route is the POST route that asked for it.
	Route string
	Rows  int
}

// OpenExportFileHandler opens a ready file for its requester.
type OpenExportFileHandler struct {
	get         GetExportHandler
	store       ObjectReader
	permissions map[string][]string
	ifHeld      map[string][]string
	now         func() time.Time
}

// NewOpenExportFileHandler wires the handler; permissions and ifHeld are keyed by POST route.
func NewOpenExportFileHandler(requests requestReadModel, store ObjectReader, permissions, ifHeld map[string][]string, now func() time.Time) OpenExportFileHandler {
	if store == nil || now == nil {
		panic("query: NewOpenExportFileHandler needs every dependency")
	}
	return OpenExportFileHandler{get: NewGetExportHandler(requests), store: store, permissions: permissions, ifHeld: ifHeld, now: now}
}

// Handle refuses with exportrequest.ErrNotFound, ErrNotReady, ErrExpired or ErrForbidden.
func (h OpenExportFileHandler) Handle(ctx context.Context, q OpenExportFileQuery) (ExportFile, error) {
	r, err := h.get.visible(ctx, q.GetExportQuery)
	if err != nil {
		return ExportFile{}, fmt.Errorf("open export file: %w", err)
	}
	if err := r.Downloadable(h.now()); err != nil {
		return ExportFile{}, fmt.Errorf("open export file: %w", err)
	}
	// an export this build no longer makes cannot be checked, so it is not served
	needed, ok := h.permissions[r.Spec().Route]
	if !ok {
		return ExportFile{}, fmt.Errorf("open export file: %w", exportrequest.ErrNotFound)
	}
	if slices.ContainsFunc(needed, func(p string) bool { return !q.Can(p) }) {
		return ExportFile{}, ErrForbidden
	}
	if lost, err := lostSinceAsk(ctx, r.Claims(), h.ifHeld[r.Spec().Route], q.Can); err != nil {
		return ExportFile{}, fmt.Errorf("open export file: %w", err)
	} else if lost {
		return ExportFile{}, ErrForbidden
	}
	body, _, err := h.store.Get(ctx, r.ObjectKey())
	// the bucket's lifecycle removed it
	if errors.Is(err, objectstore.ErrObjectNotFound) {
		return ExportFile{}, fmt.Errorf("open export file: %w", exportrequest.ErrExpired)
	}
	if err != nil {
		return ExportFile{}, fmt.Errorf("open export file: %w", err)
	}
	return ExportFile{Body: body, FileName: r.FileName(), Format: r.Spec().Format, Route: r.Spec().Route, Rows: r.RowCount()}, nil
}

// lostSinceAsk reports whether the file was built with a permission the requester no longer holds.
func lostSinceAsk(ctx context.Context, stored []byte, ifHeld []string, can func(string) bool) (bool, error) {
	if len(ifHeld) == 0 {
		return false, nil
	}
	var claims tokenclaims.Claims
	if err := json.Unmarshal(stored, &claims); err != nil {
		return false, fmt.Errorf("stored claims: %w", err)
	}
	then := authn.ActingAs(ctx, &claims)
	return slices.ContainsFunc(ifHeld, func(p string) bool { return authn.Satisfies(then, p) && !can(p) }), nil
}
