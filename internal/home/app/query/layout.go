package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/domain/memberlayout"
)

// LayoutView is a member's layout as answered; reset (the default board) until one is saved.
type LayoutView struct {
	Kind    string     `json:"kind"`
	Lanes   [][]string `json:"lanes"`
	Hidden  []string   `json:"hidden"`
	Reset   bool       `json:"reset"`
	Version int64      `json:"version"`
}

// LayoutReader reads members' own layouts.
type LayoutReader interface {
	GetByKeys(ctx context.Context, tenantID tenancy.ID, member, kind string) (*memberlayout.MemberLayout, error)
}

// GetLayoutQuery asks for the member's own layout of one Home kind.
type GetLayoutQuery struct {
	TenantID     tenancy.ID
	MembershipID string
	Kind         Kind
}

// GetLayoutHandler answers it.
type GetLayoutHandler struct{ layouts LayoutReader }

// NewGetLayoutHandler wires the handler.
func NewGetLayoutHandler(r LayoutReader) GetLayoutHandler {
	if r == nil {
		panic("query: NewGetLayoutHandler needs its reader")
	}
	return GetLayoutHandler{layouts: r}
}

// Handle answers the layout.
func (h GetLayoutHandler) Handle(ctx context.Context, q GetLayoutQuery) (LayoutView, error) {
	m, err := h.layouts.GetByKeys(ctx, q.TenantID, q.MembershipID, string(q.Kind))
	if err != nil {
		return LayoutView{}, err
	}
	return layoutView(m), nil
}

func layoutView(m *memberlayout.MemberLayout) LayoutView {
	l := m.Layout()
	v := LayoutView{Kind: m.Kind(), Lanes: l.Lanes, Hidden: l.Hidden, Reset: l.Reset, Version: m.Version()}
	if v.Lanes == nil {
		v.Lanes = [][]string{}
	}
	if v.Hidden == nil {
		v.Hidden = []string{}
	}
	return v
}
