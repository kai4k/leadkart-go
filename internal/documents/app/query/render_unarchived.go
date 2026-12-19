package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LetteredPicturer is a document's data that takes the company's letterhead: a pointer to a struct that
// embeds [printdoc.Sheet].
type LetteredPicturer interface {
	printdoc.Picturer
	SetLetterhead(l printdoc.Letterhead)
}

// RenderUnarchivedQuery prints one document that is not kept, such as a statement or a report.
type RenderUnarchivedQuery struct {
	TenantID tenant.ID
	Template string
	Data     LetteredPicturer
	// Day is the day the letterhead is as of: the licences valid on it are printed.
	Day time.Time
}

type letterheadReader interface {
	Letterhead(ctx context.Context, tenantID tenant.ID, day time.Time) (printdoc.Letterhead, error)
}

type pageRenderer interface {
	Render(name string, data printdoc.Picturer, copyLabel string) (printdoc.Page, error)
}

type pdfConverter interface {
	Convert(ctx context.Context, p printdoc.Page) ([]byte, error)
}

// RenderUnarchivedHandler prints a document and stores nothing.
type RenderUnarchivedHandler struct {
	letterheads letterheadReader
	pages       pageRenderer
	converter   pdfConverter
}

// NewRenderUnarchivedHandler wires the handler.
func NewRenderUnarchivedHandler(l letterheadReader, p pageRenderer, c pdfConverter) RenderUnarchivedHandler {
	if l == nil || p == nil || c == nil {
		panic("query: NewRenderUnarchivedHandler letterheads, pages and converter required")
	}
	return RenderUnarchivedHandler{letterheads: l, pages: p, converter: c}
}

// Handle answers the PDF ([printdoc.ErrRendererUnavailable]).
func (h RenderUnarchivedHandler) Handle(ctx context.Context, q RenderUnarchivedQuery) ([]byte, error) {
	if q.TenantID.IsZero() || q.Data == nil {
		return nil, errors.New("render unarchived: tenant id and data required")
	}
	letterhead, err := h.letterheads.Letterhead(ctx, q.TenantID, q.Day)
	if err != nil {
		return nil, fmt.Errorf("render unarchived: letterhead: %w", err)
	}
	q.Data.SetLetterhead(letterhead)
	page, err := h.pages.Render(q.Template, q.Data, "")
	if err != nil {
		return nil, fmt.Errorf("render unarchived: %w", err)
	}
	pdf, err := h.converter.Convert(ctx, page)
	if err != nil {
		return nil, fmt.Errorf("render unarchived: %w", err)
	}
	return pdf, nil
}
