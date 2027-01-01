package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
)

// SeriesReader is the series read side.
type SeriesReader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id taskseries.ID) (*taskseries.Series, error)
	ListPage(ctx context.Context, tenantID tenancy.ID, f taskseries.ListFilter, cursor pagination.Cursor, pageSize int) (taskseries.Page, error)
}

// SeriesView is one series as read.
type SeriesView struct {
	ID         taskseries.ID
	Definition taskseries.Definition
	CreatedBy  string
	CreatedAt  time.Time
	NextOn     time.Time
	Active     bool
	PausedAt   time.Time
	PausedBy   string
	Version    int64
}

func seriesView(s *taskseries.Series) SeriesView {
	return SeriesView{
		ID: s.ID(), Definition: s.Definition(), CreatedBy: s.CreatedBy(), CreatedAt: s.CreatedAt(),
		NextOn: s.NextOn(), Active: s.Active(), PausedAt: s.PausedAt(), PausedBy: s.PausedBy(), Version: s.Version(),
	}
}

// SeriesPage is one page of series.
type SeriesPage = pagination.Page[SeriesView]

// GetSeriesQuery names one series.
type GetSeriesQuery struct {
	TenantID tenancy.ID
	SeriesID taskseries.ID
}

// GetSeriesHandler answers one series.
type GetSeriesHandler struct{ repo SeriesReader }

// NewGetSeriesHandler wires the handler.
func NewGetSeriesHandler(repo SeriesReader) GetSeriesHandler {
	if repo == nil {
		panic("query: NewGetSeriesHandler repo required")
	}
	return GetSeriesHandler{repo: repo}
}

// Handle returns the series.
func (h GetSeriesHandler) Handle(ctx context.Context, q GetSeriesQuery) (SeriesView, error) {
	s, err := h.repo.GetByID(ctx, q.TenantID, q.SeriesID)
	if err != nil {
		return SeriesView{}, fmt.Errorf("tasks series get: %w", err)
	}
	return seriesView(s), nil
}

// ListSeriesQuery is one page of the company's series.
type ListSeriesQuery struct {
	TenantID tenancy.ID
	Filter   taskseries.ListFilter
	Cursor   pagination.Cursor
	PageSize int
}

// ListSeriesHandler answers the list of series.
type ListSeriesHandler struct{ repo SeriesReader }

// NewListSeriesHandler wires the handler.
func NewListSeriesHandler(repo SeriesReader) ListSeriesHandler {
	if repo == nil {
		panic("query: NewListSeriesHandler repo required")
	}
	return ListSeriesHandler{repo: repo}
}

// Handle returns one page in the filter's order.
func (h ListSeriesHandler) Handle(ctx context.Context, q ListSeriesQuery) (SeriesPage, error) {
	page, err := h.repo.ListPage(ctx, q.TenantID, q.Filter, q.Cursor, q.PageSize)
	if err != nil {
		return SeriesPage{}, fmt.Errorf("tasks series list: %w", err)
	}
	out := SeriesPage{Items: make([]SeriesView, 0, len(page.Items)), NextCursor: page.NextCursor, HasMore: page.HasMore}
	for _, s := range page.Items {
		out.Items = append(out.Items, seriesView(s))
	}
	return out, nil
}
