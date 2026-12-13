package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// LinkMakersCommand is the suppliers Purchase landed (their import source keys) and the member or
// LeadKart staff who imported them, for the products an import left waiting on those makers.
type LinkMakersCommand struct {
	TenantID     tenant.ID
	Actor        bulkimport.Actor
	SupplierKeys []string
}

// LinkedMaker is the products one landed supplier's key linked.
type LinkedMaker struct {
	SupplierKey string
	ProductIDs  []product.ID
}

// LinkMakersResult says what the relink did, for the subscriber's log (the audit trail names the
// products): Linked per supplier key; Refused the products whose maker name the domain would not take.
type LinkMakersResult struct {
	Linked  []LinkedMaker
	Refused []product.ID
}

// LinkMakersHandler links, for each landed supplier, the products that named it as their maker
// before it landed (owner decision 2026-12-13; ADR 0081/0084 addendum). The supplier is read through
// the same bridge the importer uses (a read only); each product is changed by its own aggregate
// ([product.Product.LinkMaker]), so a maker set by hand, a product already linked and a redelivery are
// all left alone.
type LinkMakersHandler struct {
	products  product.Repository
	suppliers SupplierFactsReader
	now       func() time.Time
}

// NewLinkMakersHandler wires the handler.
func NewLinkMakersHandler(products product.Repository, suppliers SupplierFactsReader, now func() time.Time) LinkMakersHandler {
	if products == nil || suppliers == nil || now == nil {
		panic("command: NewLinkMakersHandler products, suppliers and clock required")
	}
	return LinkMakersHandler{products: products, suppliers: suppliers, now: now}
}

// Handle links the waiting products of every key. Each product is its own transaction: one that
// fails is returned (the event is redelivered, and what linked stays linked).
func (h LinkMakersHandler) Handle(ctx context.Context, cmd LinkMakersCommand) (LinkMakersResult, error) {
	var out LinkMakersResult
	if len(cmd.SupplierKeys) == 0 {
		return out, nil
	}
	waiting, err := h.products.ListIDsByPendingMakerKeys(ctx, cmd.TenantID, cmd.SupplierKeys)
	if err != nil {
		return out, fmt.Errorf("read the products waiting on a maker: %w", err)
	}
	if len(waiting) == 0 {
		return out, nil
	}
	keys := make([]string, 0, len(waiting))
	for k := range waiting {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	facts, err := h.suppliers.Facts(ctx, cmd.TenantID, SupplierFactsAsk{Keys: keys})
	if err != nil {
		return out, fmt.Errorf("read the suppliers: %w", err)
	}
	by := linkAuthor(cmd.Actor)
	now := h.now()
	for _, key := range keys {
		fact, landed := facts.ByKey[key]
		if !landed {
			continue
		}
		linked := LinkedMaker{SupplierKey: key}
		for _, id := range waiting[key] {
			changed := false
			err := h.products.UpdateByID(ctx, cmd.TenantID, id, func(p *product.Product) (bool, error) {
				var err error
				changed, err = p.LinkMaker(key, fact.Name, by, now)
				return changed, err
			})
			switch {
			case errors.Is(err, product.ErrInvalid):
				out.Refused = append(out.Refused, id)
			case err != nil:
				return out, fmt.Errorf("link the maker of product %s: %w", id, err)
			case changed:
				linked.ProductIDs = append(linked.ProductIDs, id)
			}
		}
		if len(linked.ProductIDs) > 0 {
			out.Linked = append(out.Linked, linked)
		}
	}
	return out, nil
}

// linkAuthor is the member the link is recorded under: the importer, none for LeadKart staff.
func linkAuthor(a bulkimport.Actor) membership.ID {
	if a.MembershipID == uuid.Nil {
		return ""
	}
	return membership.ID(a.MembershipID.String())
}
