package query

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// memberNames names members of a company; a leaver still has a name.
type memberNames interface {
	MemberNames(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]string, error)
}

// shareLinkReadModel reads a company's links.
type shareLinkReadModel interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id sharelink.ID) (*sharelink.ShareLink, error)
	ListBySource(ctx context.Context, tenantID tenant.ID, k kind.Slug, sourceID string, limit int) ([]*sharelink.ShareLink, error)
}

// ShareLinksResult is the newest links of a document; HasMore says older ones exist.
type ShareLinksResult struct {
	Items   []ShareLinkView
	HasMore bool
}

// ShareLinksQuery asks for the links of one business document.
type ShareLinksQuery struct {
	TenantID tenant.ID
	Kind     kind.Slug
	SourceID string
	Scope    leadscope.Scope
}

// ShareLinkView is one link as its list shows it. A name is empty for an operator, and RevokedAt is
// zero while the link was not revoked.
type ShareLinkView struct {
	ID            sharelink.ID
	Variant       rendition.Variant
	ExpiresAt     time.Time
	CreatedAt     time.Time
	CreatedByName string
	RevokedAt     time.Time
	RevokeReason  string
	RevokedByName string
}

// ShareLinksHandler reads the links of a document the caller reaches.
type ShareLinksHandler struct {
	loaders printdoc.Loaders
	links   shareLinkReadModel
	names   memberNames
}

// NewShareLinksHandler wires the handler.
func NewShareLinksHandler(loaders printdoc.Loaders, links shareLinkReadModel, names memberNames) ShareLinksHandler {
	if loaders == nil || links == nil || names == nil {
		panic("query: NewShareLinksHandler needs every dependency")
	}
	return ShareLinksHandler{loaders: loaders, links: links, names: names}
}

// Handle answers the newest [sharelink.ListLimit] links, newest first (printdoc.ErrSourceNotFound).
func (h ShareLinksHandler) Handle(ctx context.Context, q ShareLinksQuery) (ShareLinksResult, error) {
	var none ShareLinksResult
	if err := h.reach(ctx, q); err != nil {
		return none, err
	}
	links, err := h.links.ListBySource(ctx, q.TenantID, q.Kind, q.SourceID, sharelink.ListLimit+1)
	if err != nil {
		return none, fmt.Errorf("share links: %w", err)
	}
	more := len(links) > sharelink.ListLimit
	items, err := h.views(ctx, q.TenantID, links[:min(len(links), sharelink.ListLimit)])
	if err != nil {
		return none, err
	}
	return ShareLinksResult{Items: items, HasMore: more}, nil
}

// One answers one link of the document (sharelink.ErrNotFound).
func (h ShareLinksHandler) One(ctx context.Context, q ShareLinksQuery, id sharelink.ID) (ShareLinkView, error) {
	var none ShareLinkView
	if err := h.reach(ctx, q); err != nil {
		return none, err
	}
	link, err := h.links.GetByID(ctx, q.TenantID, id)
	if err != nil {
		return none, fmt.Errorf("share link: %w", err)
	}
	if !link.Of(q.Kind, q.SourceID) {
		return none, fmt.Errorf("share link: %w", sharelink.ErrNotFound)
	}
	views, err := h.views(ctx, q.TenantID, []*sharelink.ShareLink{link})
	if err != nil {
		return none, err
	}
	return views[0], nil
}

func (h ShareLinksHandler) reach(ctx context.Context, q ShareLinksQuery) error {
	err := h.loaders.Reach(ctx, q.Kind, printdoc.LoadQuery{TenantID: q.TenantID, SourceID: q.SourceID, Scope: q.Scope})
	if err != nil {
		return fmt.Errorf("share links: %w", err)
	}
	return nil
}

func (h ShareLinksHandler) views(ctx context.Context, tenantID tenant.ID, links []*sharelink.ShareLink) ([]ShareLinkView, error) {
	var ids []string
	for _, l := range links {
		for _, id := range []string{l.CreatedBy().MembershipID.String(), l.RevokedBy().MembershipID.String()} {
			if id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	named := map[string]string{}
	if len(ids) > 0 {
		var err error
		if named, err = h.names.MemberNames(ctx, tenancy.ID(tenantID), ids); err != nil {
			return nil, fmt.Errorf("share link names: %w", err)
		}
	}
	out := make([]ShareLinkView, len(links))
	for i, l := range links {
		out[i] = ShareLinkView{
			ID: l.ID(), Variant: l.Variant(), ExpiresAt: l.ExpiresAt(), CreatedAt: l.CreatedAt(),
			CreatedByName: named[l.CreatedBy().MembershipID.String()], RevokedAt: l.RevokedAt(),
			RevokeReason: l.RevokeReason(), RevokedByName: named[l.RevokedBy().MembershipID.String()],
		}
	}
	return out, nil
}
