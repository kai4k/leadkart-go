// Package query holds the exports module's reads.
package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

// GetExportQuery asks for one request as one member.
type GetExportQuery struct {
	TenantID     tenancy.ID
	MembershipID string
	ID           exportrequest.ID
}

// requestReadModel is the read the exports queries need.
type requestReadModel interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id exportrequest.ID) (*exportrequest.ExportRequest, error)
}

// ExportView is one request as its requester sees it.
type ExportView struct {
	Status string
	Format string
	// FileName, Rows, ReadyAt and ExpiresAt are zero until ready.
	FileName  string
	Rows      int
	ReadyAt   time.Time
	ExpiresAt time.Time
}

// GetExportHandler reads a request for its requester.
type GetExportHandler struct {
	requests requestReadModel
}

// NewGetExportHandler wires the handler.
func NewGetExportHandler(requests requestReadModel) GetExportHandler {
	if requests == nil {
		panic("query: NewGetExportHandler needs a read model")
	}
	return GetExportHandler{requests: requests}
}

// Handle answers the request, or exportrequest.ErrNotFound for anyone but its requester.
func (h GetExportHandler) Handle(ctx context.Context, q GetExportQuery) (ExportView, error) {
	r, err := h.visible(ctx, q)
	if err != nil {
		return ExportView{}, err
	}
	return ExportView{
		Status: string(r.Status()), Format: r.Spec().Format, FileName: r.FileName(),
		Rows: r.RowCount(), ReadyAt: r.ReadyAt(), ExpiresAt: r.ExpiresAt(),
	}, nil
}

func (h GetExportHandler) visible(ctx context.Context, q GetExportQuery) (*exportrequest.ExportRequest, error) {
	r, err := h.requests.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return nil, fmt.Errorf("get export: %w", err)
	}
	if !r.VisibleTo(q.MembershipID) {
		return nil, fmt.Errorf("get export: %w", exportrequest.ErrNotFound)
	}
	return r, nil
}
