package command

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// documentRenderer answers the archived PDF of a document, printing it when none is archived.
type documentRenderer interface {
	Handle(ctx context.Context, cmd RenderDocumentCommand) (RenderResult, error)
}

// CreateShareLinkCommand asks for a public link to one business document.
type CreateShareLinkCommand struct {
	TenantID tenant.ID
	Kind     kind.Slug
	SourceID string
	// Variant is which copy the link opens; empty means the share copy.
	Variant rendition.Variant
	Params  printdoc.Params
	// Scope is how far into the company's leads the caller sees.
	Scope   leadscope.Scope
	TTLDays int
	By      sharelink.Author
}

// CreateShareLinkResult is the new link. Token is answered here and nowhere else.
type CreateShareLinkResult struct {
	ID        sharelink.ID
	Token     string
	ExpiresAt time.Time
}

// CreateShareLinkHandler archives the document, then links to that file.
type CreateShareLinkHandler struct {
	render documentRenderer
	links  sharelink.Repository
	now    func() time.Time
	newID  func() sharelink.ID
	random io.Reader
}

// NewCreateShareLinkHandler wires the handler.
func NewCreateShareLinkHandler(render documentRenderer, links sharelink.Repository, now func() time.Time, newID func() sharelink.ID, random io.Reader) CreateShareLinkHandler {
	if render == nil || links == nil || now == nil || newID == nil || random == nil {
		panic("command: NewCreateShareLinkHandler needs every dependency")
	}
	return CreateShareLinkHandler{render: render, links: links, now: now, newID: newID, random: random}
}

// Handle makes the link: sharelink.ErrInvalid for a lifetime out of bounds, else what
// [RenderDocumentHandler.Handle] refuses.
func (h CreateShareLinkHandler) Handle(ctx context.Context, cmd CreateShareLinkCommand) (CreateShareLinkResult, error) {
	var none CreateShareLinkResult
	if cmd.TTLDays < 1 || cmd.TTLDays > sharelink.MaxTTLDays {
		return none, fmt.Errorf("create share link: %w: ttl", sharelink.ErrInvalid)
	}
	if cmd.Variant == "" {
		cmd.Variant = rendition.VariantShare
	}
	res, err := h.render.Handle(ctx, RenderDocumentCommand{
		TenantID: cmd.TenantID, Kind: cmd.Kind, SourceID: cmd.SourceID, Variant: cmd.Variant,
		Params: cmd.Params, Scope: cmd.Scope, By: cmd.By, Trigger: rendition.TriggerRequested,
	})
	if err != nil {
		return none, fmt.Errorf("create share link: %w", err)
	}
	_ = res.Body.Close()
	token, err := sharelink.NewToken(h.random)
	if err != nil {
		return none, fmt.Errorf("create share link: %w", err)
	}
	link, err := sharelink.NewShareLink(h.newID(), cmd.TenantID, res.Rendition, cmd.TTLDays, token, cmd.By, h.now())
	if err != nil {
		return none, fmt.Errorf("create share link: %w", err)
	}
	if err := h.links.Add(ctx, link); err != nil {
		return none, fmt.Errorf("create share link: %w", err)
	}
	return CreateShareLinkResult{ID: link.ID(), Token: token, ExpiresAt: link.ExpiresAt()}, nil
}
