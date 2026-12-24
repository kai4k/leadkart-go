// Package command holds the exports module's writes.
package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

// RequestExportCommand is one member's ask for a file.
type RequestExportCommand struct {
	TenantID     tenancy.ID
	MembershipID string
	Spec         exportrequest.Spec
	// Claims are the requester's verified claims, encoded.
	Claims []byte
}

// RequestExportHandler records an ask; the job builds the file.
type RequestExportHandler struct {
	requests exportrequest.Repository
	newID    func() exportrequest.ID
	now      func() time.Time
}

// NewRequestExportHandler wires the handler.
func NewRequestExportHandler(requests exportrequest.Repository, newID func() exportrequest.ID, now func() time.Time) RequestExportHandler {
	if requests == nil || newID == nil || now == nil {
		panic("command: NewRequestExportHandler needs every dependency")
	}
	return RequestExportHandler{requests: requests, newID: newID, now: now}
}

// Handle returns the id to poll: the pending one's when the same ask is already waiting.
// exportrequest.ErrPendingLimit refuses a member with too many waiting.
func (h RequestExportHandler) Handle(ctx context.Context, cmd RequestExportCommand) (exportrequest.ID, error) {
	r, err := exportrequest.New(h.newID(), cmd.TenantID, cmd.MembershipID, cmd.Spec, cmd.Claims, h.now())
	if err != nil {
		return "", fmt.Errorf("request export: %w", err)
	}
	id, err := h.requests.Add(ctx, r)
	if err != nil {
		return "", fmt.Errorf("request export: %w", err)
	}
	return id, nil
}
