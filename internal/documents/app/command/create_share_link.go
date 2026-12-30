package command

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
)

// documentReader reads what a document prints, refusing one that cannot be printed.
type documentReader interface {
	Handle(ctx context.Context, q printdoc.Request) (printdoc.Header, error)
}

// CreateShareLinkCommand asks for a public link to one business document.
type CreateShareLinkCommand struct {
	TenantID tenancy.ID
	Kind     kind.Slug
	SourceID string
	Params   printdoc.Params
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

// CreateShareLinkHandler links to a document the caller can print now.
type CreateShareLinkHandler struct {
	documents documentReader
	links     sharelink.Repository
	now       func() time.Time
	newID     func() sharelink.ID
	random    io.Reader
}

// NewCreateShareLinkHandler wires the handler.
func NewCreateShareLinkHandler(documents documentReader, links sharelink.Repository, now func() time.Time, newID func() sharelink.ID, random io.Reader) CreateShareLinkHandler {
	if documents == nil || links == nil || now == nil || newID == nil || random == nil {
		panic("command: NewCreateShareLinkHandler needs every dependency")
	}
	return CreateShareLinkHandler{documents: documents, links: links, now: now, newID: newID, random: random}
}

// Handle makes the link: sharelink.ErrInvalid for a lifetime out of bounds, else what reading the
// document refuses.
func (h CreateShareLinkHandler) Handle(ctx context.Context, cmd CreateShareLinkCommand) (CreateShareLinkResult, error) {
	var none CreateShareLinkResult
	if cmd.TTLDays < 1 || cmd.TTLDays > sharelink.MaxTTLDays {
		return none, fmt.Errorf("create share link: %w: ttl", sharelink.ErrInvalid)
	}
	doc, err := h.documents.Handle(ctx, printdoc.Request{Kind: cmd.Kind, LoadQuery: printdoc.LoadQuery{
		TenantID: cmd.TenantID, SourceID: cmd.SourceID, Scope: cmd.Scope, Params: cmd.Params,
	}})
	if err != nil {
		return none, fmt.Errorf("create share link: %w", err)
	}
	// The link keeps the period the read resolved, else a statement's would move with today.
	params := cmd.Params
	if p, ok := doc.(interface{ Period() printdoc.Params }); ok {
		params = p.Period()
	}
	token, err := sharelink.NewToken(h.random)
	if err != nil {
		return none, fmt.Errorf("create share link: %w", err)
	}
	link, err := sharelink.NewShareLink(h.newID(), cmd.TenantID, sharelink.Target{
		Kind: cmd.Kind, SourceID: cmd.SourceID, From: params.From, To: params.To,
	}, cmd.TTLDays, token, cmd.By, h.now())
	if err != nil {
		return none, fmt.Errorf("create share link: %w", err)
	}
	if err := h.links.Add(ctx, link); err != nil {
		return none, fmt.Errorf("create share link: %w", err)
	}
	return CreateShareLinkResult{ID: link.ID(), Token: token, ExpiresAt: link.ExpiresAt()}, nil
}
