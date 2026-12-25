package query

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
)

// ErrSharedDocumentNotFound is the one answer for a token that opens nothing: malformed, unknown,
// expired and revoked are not told apart.
var ErrSharedDocumentNotFound = errors.New("documents: shared document not found")

// SharedDocumentQuery asks for what a token opens at Now.
type SharedDocumentQuery struct {
	Token string
	Now   time.Time
}

// sharedLinkReadModel finds the link a token opens.
type sharedLinkReadModel interface {
	GetByTokenHash(ctx context.Context, hash [sha256.Size]byte) (*sharelink.ShareLink, error)
}

// sharedFileReadModel reads the archived file a link points at.
type sharedFileReadModel interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id rendition.ID) (*rendition.Rendition, error)
}

// SharedDocumentView is the page a token opens.
type SharedDocumentView struct {
	HTML []byte
	Kind string
}

// SharedDocumentHandler opens the page of a share link for a caller who has only its token.
type SharedDocumentHandler struct {
	links      sharedLinkReadModel
	renditions sharedFileReadModel
	files      printdoc.ContentGetter
}

// NewSharedDocumentHandler wires the handler.
func NewSharedDocumentHandler(links sharedLinkReadModel, renditions sharedFileReadModel, files printdoc.ContentGetter) SharedDocumentHandler {
	if links == nil || renditions == nil || files == nil {
		panic("query: NewSharedDocumentHandler needs every dependency")
	}
	return SharedDocumentHandler{links: links, renditions: renditions, files: files}
}

// Handle answers the page.
func (h SharedDocumentHandler) Handle(ctx context.Context, q SharedDocumentQuery) (SharedDocumentView, error) {
	var none SharedDocumentView
	// A malformed token is looked up too (the hash of nothing), so it costs what an unknown one does.
	hash, wellFormed := sharelink.HashToken(q.Token)
	link, err := h.links.GetByTokenHash(ctx, hash)
	if errors.Is(err, sharelink.ErrNotFound) || (err == nil && (!wellFormed || !link.Usable(q.Now))) {
		return none, ErrSharedDocumentNotFound
	}
	if err != nil {
		return none, fmt.Errorf("shared document: %w", err)
	}
	r, err := h.renditions.GetByID(ctx, link.TenantID(), link.RenditionID())
	if err != nil {
		return none, linkFailure(link, err)
	}
	page, err := printdoc.Inline(ctx, h.files, link.TenantID(), r.Content())
	if err != nil {
		return none, linkFailure(link, err)
	}
	return SharedDocumentView{HTML: page, Kind: string(link.Kind())}, nil
}

// linkFailure names the link, never the token. A page or picture that is gone is for good, so it also reads as
// ErrSharedDocumentNotFound; anything else is a fault.
func linkFailure(link *sharelink.ShareLink, err error) error {
	if errors.Is(err, rendition.ErrNotFound) || errors.Is(err, file.ErrNotFound) {
		return fmt.Errorf("shared document: link %s: %w: %w", link.ID(), ErrSharedDocumentNotFound, err)
	}
	return fmt.Errorf("shared document: link %s: %w", link.ID(), err)
}
