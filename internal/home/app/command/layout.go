// Package command is the home module's writes: a member's own widget layout.
package command

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/domain/memberlayout"
)

// SaveLayoutCommand replaces the member's own layout of one Home kind.
type SaveLayoutCommand struct {
	TenantID     tenancy.ID
	MembershipID string
	Kind         string
	Layout       memberlayout.Layout
	Version      int64
}

// SaveLayoutHandler saves a layout.
type SaveLayoutHandler struct {
	layouts memberlayout.Repository
	now     func() time.Time
}

// NewSaveLayoutHandler wires the handler.
func NewSaveLayoutHandler(r memberlayout.Repository, now func() time.Time) SaveLayoutHandler {
	if r == nil || now == nil {
		panic("command: NewSaveLayoutHandler needs its repository and clock")
	}
	return SaveLayoutHandler{layouts: r, now: now}
}

// Handle saves over the version the member read.
func (h SaveLayoutHandler) Handle(ctx context.Context, c SaveLayoutCommand) error {
	return h.layouts.UpdateByID(ctx, c.TenantID, c.MembershipID, c.Kind, func(m *memberlayout.MemberLayout) error {
		return m.Replace(c.Layout, c.Version, h.now())
	})
}

// ResetLayoutCommand returns the member's own layout of one Home kind to the default.
type ResetLayoutCommand struct {
	TenantID     tenancy.ID
	MembershipID string
	Kind         string
}

// ResetLayoutHandler resets a layout.
type ResetLayoutHandler struct {
	layouts memberlayout.Repository
	now     func() time.Time
}

// NewResetLayoutHandler wires the handler.
func NewResetLayoutHandler(r memberlayout.Repository, now func() time.Time) ResetLayoutHandler {
	if r == nil || now == nil {
		panic("command: NewResetLayoutHandler needs its repository and clock")
	}
	return ResetLayoutHandler{layouts: r, now: now}
}

// Handle stores the reset.
func (h ResetLayoutHandler) Handle(ctx context.Context, c ResetLayoutCommand) error {
	return h.layouts.UpdateByID(ctx, c.TenantID, c.MembershipID, c.Kind, func(m *memberlayout.MemberLayout) error {
		m.Reset(h.now())
		return nil
	})
}
