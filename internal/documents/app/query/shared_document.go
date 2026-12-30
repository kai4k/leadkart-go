package query

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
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

// SharedDocumentHandler reads the document of a share link for a caller who has only its token.
type SharedDocumentHandler struct {
	links     sharedLinkReadModel
	documents PrintDocumentHandler
}

// NewSharedDocumentHandler wires the handler.
func NewSharedDocumentHandler(links sharedLinkReadModel, documents PrintDocumentHandler) SharedDocumentHandler {
	if links == nil {
		panic("query: NewSharedDocumentHandler needs every dependency")
	}
	return SharedDocumentHandler{links: links, documents: documents}
}

// Handle answers the print data of the linked record.
func (h SharedDocumentHandler) Handle(ctx context.Context, q SharedDocumentQuery) (printdoc.Header, error) {
	// A malformed token is looked up too (the hash of nothing), so it costs what an unknown one does.
	hash, wellFormed := sharelink.HashToken(q.Token)
	link, err := h.links.GetByTokenHash(ctx, hash)
	if errors.Is(err, sharelink.ErrNotFound) || (err == nil && (!wellFormed || !link.Usable(q.Now))) {
		return nil, ErrSharedDocumentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("shared document: %w", err)
	}
	target := link.Target()
	// The maker's reach was checked when the link was made; its holder has no leads of their own.
	doc, err := h.documents.Handle(ctx, printdoc.Request{Kind: target.Kind, LoadQuery: printdoc.LoadQuery{
		TenantID: link.TenantID(), SourceID: target.SourceID, Scope: leadscope.All(),
		Params: printdoc.Params{From: target.From, To: target.To},
	}})
	if err != nil {
		return nil, linkFailure(link, err)
	}
	return doc, nil
}

// linkFailure names the link, never the token. A record that no longer prints also reads as
// ErrSharedDocumentNotFound; anything else is a fault.
func linkFailure(link *sharelink.ShareLink, err error) error {
	if errors.Is(err, printdoc.ErrSourceNotFound) || errors.Is(err, printdoc.ErrSourceNotReady) || errors.Is(err, kind.ErrUnknown) {
		return fmt.Errorf("shared document: link %s: %w: %w", link.ID(), ErrSharedDocumentNotFound, err)
	}
	return fmt.Errorf("shared document: link %s: %w", link.ID(), err)
}
