package query

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
)

// ErrSharedDocumentNotFound is the one answer for a token that opens nothing: malformed, unknown,
// expired and revoked are not told apart.
var ErrSharedDocumentNotFound = errors.New("documents: shared document not found")

// ErrObjectNotFound is the store port's answer for a key that holds no object.
var ErrObjectNotFound = objectstore.ErrObjectNotFound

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

// SharedDocumentView is the file a token opens; the caller closes Body.
type SharedDocumentView struct {
	Body   io.ReadCloser
	Number string
	Kind   string
	Size   int64
}

// SharedDocumentHandler opens the file of a share link for a caller who has only its token.
type SharedDocumentHandler struct {
	links      sharedLinkReadModel
	renditions sharedFileReadModel
	store      objectGetter
}

// NewSharedDocumentHandler wires the handler.
func NewSharedDocumentHandler(links sharedLinkReadModel, renditions sharedFileReadModel, store objectGetter) SharedDocumentHandler {
	if links == nil || renditions == nil || store == nil {
		panic("query: NewSharedDocumentHandler needs every dependency")
	}
	return SharedDocumentHandler{links: links, renditions: renditions, store: store}
}

// Handle answers the file.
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
	body, _, err := h.store.Get(ctx, r.ObjectKey())
	if err != nil {
		return none, linkFailure(link, err)
	}
	return SharedDocumentView{Body: body, Number: r.Number(), Kind: string(link.Kind()), Size: r.SizeBytes()}, nil
}

// linkFailure names the link, never the token. A file that is gone is for good, so it also reads as
// ErrSharedDocumentNotFound; anything else is a fault.
func linkFailure(link *sharelink.ShareLink, err error) error {
	if errors.Is(err, rendition.ErrNotFound) || errors.Is(err, ErrObjectNotFound) {
		return fmt.Errorf("shared document: link %s: %w: %w", link.ID(), ErrSharedDocumentNotFound, err)
	}
	return fmt.Errorf("shared document: link %s: %w", link.ID(), err)
}
