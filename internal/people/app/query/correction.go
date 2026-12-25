package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/correction"
)

// CorrectionReadModel reads corrections.
type CorrectionReadModel interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id correction.ID) (*correction.Correction, error)
	List(ctx context.Context, q ListCorrectionsQuery) (pagination.Page[*correction.Correction], error)
}

// ListCorrectionsQuery is one page of corrections, newest first; a nil Members means everyone's,
// zero From and To mean every date.
type ListCorrectionsQuery struct {
	TenantID tenancy.ID
	Members  []string
	State    correction.State
	From, To time.Time
	ByDate   bool // by business date rather than by when asked
	Cursor   pagination.Cursor
	PageSize int
}

// CorrectionView is one correction as read.
type CorrectionView correction.Snapshot

// GetCorrectionHandler reads one correction.
type GetCorrectionHandler struct{ read CorrectionReadModel }

// NewGetCorrectionHandler wires the handler.
func NewGetCorrectionHandler(read CorrectionReadModel) GetCorrectionHandler {
	if read == nil {
		panic("query: NewGetCorrectionHandler read model required")
	}
	return GetCorrectionHandler{read: read}
}

// GetCorrectionQuery names one correction.
type GetCorrectionQuery struct {
	TenantID tenancy.ID
	ID       correction.ID
}

// Handle answers it.
func (h GetCorrectionHandler) Handle(ctx context.Context, q GetCorrectionQuery) (CorrectionView, error) {
	c, err := h.read.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return CorrectionView{}, fmt.Errorf("get correction: %w", err)
	}
	return CorrectionView(c.Snapshot()), nil
}

// ListCorrectionsHandler reads a page of corrections.
type ListCorrectionsHandler struct{ read CorrectionReadModel }

// NewListCorrectionsHandler wires the handler.
func NewListCorrectionsHandler(read CorrectionReadModel) ListCorrectionsHandler {
	if read == nil {
		panic("query: NewListCorrectionsHandler read model required")
	}
	return ListCorrectionsHandler{read: read}
}

// Handle answers the page.
func (h ListCorrectionsHandler) Handle(ctx context.Context, q ListCorrectionsQuery) (pagination.Page[CorrectionView], error) {
	page, err := h.read.List(ctx, q)
	if err != nil {
		return pagination.Page[CorrectionView]{}, fmt.Errorf("list corrections: %w", err)
	}
	out := pagination.Page[CorrectionView]{Items: make([]CorrectionView, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
	for _, c := range page.Items {
		out.Items = append(out.Items, CorrectionView(c.Snapshot()))
	}
	return out, nil
}
