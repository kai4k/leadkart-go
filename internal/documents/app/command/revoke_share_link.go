package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// RevokeShareLinkCommand ends one link of one business document.
type RevokeShareLinkCommand struct {
	TenantID tenant.ID
	Kind     kind.Slug
	SourceID string
	Scope    leadscope.Scope
	LinkID   sharelink.ID
	Reason   string
	By       sharelink.Author
}

// RevokeShareLinkHandler revokes a link of a document the caller reaches.
type RevokeShareLinkHandler struct {
	loaders printdoc.Loaders
	links   sharelink.Repository
	now     func() time.Time
}

// NewRevokeShareLinkHandler wires the handler.
func NewRevokeShareLinkHandler(loaders printdoc.Loaders, links sharelink.Repository, now func() time.Time) RevokeShareLinkHandler {
	if loaders == nil || links == nil || now == nil {
		panic("command: NewRevokeShareLinkHandler needs every dependency")
	}
	return RevokeShareLinkHandler{loaders: loaders, links: links, now: now}
}

// Handle revokes: printdoc.ErrSourceNotFound, sharelink.ErrNotFound (also for a link of another
// document), sharelink.ErrAlreadyRevoked and sharelink.ErrInvalid (reason) refuse it.
func (h RevokeShareLinkHandler) Handle(ctx context.Context, cmd RevokeShareLinkCommand) error {
	err := h.loaders.Reach(ctx, cmd.Kind, printdoc.LoadQuery{TenantID: cmd.TenantID, SourceID: cmd.SourceID, Scope: cmd.Scope})
	if err != nil {
		return fmt.Errorf("revoke share link: %w", err)
	}
	err = h.links.UpdateByID(ctx, cmd.TenantID, cmd.LinkID, func(l *sharelink.ShareLink) (bool, error) {
		if !l.Of(cmd.Kind, cmd.SourceID) {
			return false, sharelink.ErrNotFound
		}
		return true, l.Revoke(cmd.Reason, cmd.By, h.now())
	})
	if err != nil {
		return fmt.Errorf("revoke share link: %w", err)
	}
	return nil
}
