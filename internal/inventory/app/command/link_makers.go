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
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// linkChunk is how many records one transaction links: a maker named by thousands of rows is linked in
// a few set-based transactions (one lock, one pipelined write, one outbox drain each), each well inside
// a handler attempt, never one transaction per record.
const linkChunk = 500

// LinkMakersCommand is the suppliers Purchase landed (their import source keys) and the member or
// LeadKart staff who imported them, for the products and batches an import left waiting on those makers.
type LinkMakersCommand struct {
	TenantID     tenant.ID
	Actor        bulkimport.Actor
	SupplierKeys []string
}

// LinkWaitingCommand names the products and batches a committed chunk of Inventory's own import landed:
// the keys they wait on are linked when their supplier landed meanwhile.
type LinkWaitingCommand struct {
	TenantID   tenant.ID
	Actor      bulkimport.Actor
	ProductIDs []product.ID
	BatchIDs   []batch.ID
}

// LinkedMaker is the products and batches one landed supplier's key linked.
type LinkedMaker struct {
	SupplierKey string
	ProductIDs  []product.ID
	BatchIDs    []batch.ID
}

// LinkMakersResult says what the relink did, for the audit row: Linked per supplier key; Refused the ids of
// the records whose maker name the domain would not take.
type LinkMakersResult struct {
	Linked  []LinkedMaker
	Refused []string
}

// LinkMakersHandler links, for each landed supplier, the products and batches that named it as their maker
// before it landed (owner decision 2026-12-13; ADR 0081/0084 addendum). The supplier is read through the
// same bridge the importer uses (a read only); each record is changed by its own aggregate
// ([product.Product.LinkMaker], [batch.Batch.LinkMaker]), so a maker set by hand, a record already linked
// and a redelivery are all left alone.
type LinkMakersHandler struct {
	products  product.Repository
	batches   batch.Repository
	suppliers SupplierFactsReader
	now       func() time.Time
}

// NewLinkMakersHandler wires the handler.
func NewLinkMakersHandler(products product.Repository, batches batch.Repository, suppliers SupplierFactsReader, now func() time.Time) LinkMakersHandler {
	if products == nil || batches == nil || suppliers == nil || now == nil {
		panic("command: NewLinkMakersHandler products, batches, suppliers and clock required")
	}
	return LinkMakersHandler{products: products, batches: batches, suppliers: suppliers, now: now}
}

// LinkWaiting links the records of a committed chunk to the suppliers that have landed: it reads the keys
// the records still wait on and links them as [LinkMakersHandler.Handle] does.
func (h LinkMakersHandler) LinkWaiting(ctx context.Context, cmd LinkWaitingCommand) (LinkMakersResult, error) {
	pk, err := h.products.ListPendingMakerKeys(ctx, cmd.TenantID, cmd.ProductIDs)
	if err != nil {
		return LinkMakersResult{}, fmt.Errorf("read the keys the products wait on: %w", err)
	}
	bk, err := h.batches.ListPendingMakerKeys(ctx, cmd.TenantID, cmd.BatchIDs)
	if err != nil {
		return LinkMakersResult{}, fmt.Errorf("read the keys the batches wait on: %w", err)
	}
	keys := slices.Concat(pk, bk)
	slices.Sort(keys)
	return h.Handle(ctx, LinkMakersCommand{TenantID: cmd.TenantID, Actor: cmd.Actor, SupplierKeys: slices.Compact(keys)})
}

// Handle links the waiting records of every key. Each chunk of at most [linkChunk] records is one
// transaction; one that fails is returned (the event is redelivered, and what linked stays linked).
func (h LinkMakersHandler) Handle(ctx context.Context, cmd LinkMakersCommand) (LinkMakersResult, error) {
	var out LinkMakersResult
	if len(cmd.SupplierKeys) == 0 {
		return out, nil
	}
	waitingP, err := h.products.ListIDsByPendingMakerKeys(ctx, cmd.TenantID, cmd.SupplierKeys)
	if err != nil {
		return out, fmt.Errorf("read the products waiting on a maker: %w", err)
	}
	waitingB, err := h.batches.ListIDsByPendingMakerKeys(ctx, cmd.TenantID, cmd.SupplierKeys)
	if err != nil {
		return out, fmt.Errorf("read the batches waiting on a maker: %w", err)
	}
	var keys []string
	for k := range waitingP {
		keys = append(keys, k)
	}
	for k := range waitingB {
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return out, nil
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	facts, err := h.suppliers.Facts(ctx, cmd.TenantID, SupplierFactsAsk{Keys: keys})
	if err != nil {
		return out, fmt.Errorf("read the suppliers: %w", err)
	}
	by := linkAuthor(cmd.Actor)
	for _, key := range keys {
		fact, landed := facts.ByKey[key]
		if !landed {
			continue
		}
		linked := LinkedMaker{SupplierKey: key}
		for chunk := range slices.Chunk(waitingP[key], linkChunk) {
			ids, refused, err := h.linkProducts(ctx, cmd.TenantID, chunk, key, fact, by)
			if err != nil {
				return out, err
			}
			linked.ProductIDs = append(linked.ProductIDs, ids...)
			out.Refused = append(out.Refused, refused...)
		}
		for chunk := range slices.Chunk(waitingB[key], linkChunk) {
			ids, refused, err := h.linkBatches(ctx, cmd.TenantID, chunk, key, fact, by)
			if err != nil {
				return out, err
			}
			linked.BatchIDs = append(linked.BatchIDs, ids...)
			out.Refused = append(out.Refused, refused...)
		}
		if len(linked.ProductIDs)+len(linked.BatchIDs) > 0 {
			out.Linked = append(out.Linked, linked)
		}
	}
	return out, nil
}

func (h LinkMakersHandler) linkProducts(ctx context.Context, tid tenant.ID, ids []product.ID, key string, fact SupplierFact, by membership.ID) (linked []product.ID, refused []string, err error) {
	now := h.now()
	err = h.products.UpdateByIDs(ctx, tid, ids, func(p *product.Product) (bool, error) {
		changed, err := p.LinkMaker(key, fact.Name, by, now)
		switch {
		case errors.Is(err, product.ErrInvalid):
			refused = append(refused, p.ID().String())
			return false, nil
		case err != nil:
			return false, err
		}
		if changed {
			linked = append(linked, p.ID())
		}
		return changed, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("link the maker of %d products: %w", len(ids), err)
	}
	return linked, refused, nil
}

func (h LinkMakersHandler) linkBatches(ctx context.Context, tid tenant.ID, ids []batch.ID, key string, fact SupplierFact, by membership.ID) (linked []batch.ID, refused []string, err error) {
	now := h.now()
	maker := batch.MakerFacts{Link: batch.MakerLanded, SupplierID: fact.ID, Name: fact.Name, MfgLicence: fact.MfgLicence}
	err = h.batches.UpdateByIDs(ctx, tid, ids, func(b *batch.Batch) (bool, error) {
		changed, err := b.LinkMaker(key, maker, by, now)
		switch {
		case errors.Is(err, batch.ErrInvalid):
			refused = append(refused, b.ID().String())
			return false, nil
		case err != nil:
			return false, err
		}
		if changed {
			linked = append(linked, b.ID())
		}
		return changed, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("link the maker of %d batches: %w", len(ids), err)
	}
	return linked, refused, nil
}

// linkAuthor is the member the link is recorded under: the importer, none for LeadKart staff.
func linkAuthor(a bulkimport.Actor) membership.ID {
	if a.MembershipID == uuid.Nil {
		return ""
	}
	return membership.ID(a.MembershipID.String())
}
