package command_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product/producttest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// landedProduct adds to repo the product an earlier import landed under key (the record carries its own
// key, design 2026-12-12 section 4.2.1).
func landedProduct(t *testing.T, repo *producttest.FakeRepository, tid tenant.ID, key string) *product.Product {
	t.Helper()
	p, err := product.NewImported(testNewProductID(), tid, newMembershipID(t), uuid.Nil, bulkimport.Origin{ImportID: uuid.New(), SourceKey: key},
		product.ImportSpec{SKU: "LANDED-" + key, Name: "Landed " + key, Active: true}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, repo.AddMany(t.Context(), tid, []*product.Product{p}))
	return p
}

// chunkFacts is the facts the chunk event carried: the one feed of the Import inbox.
func chunkFacts(t *testing.T, ev integrationevents.Event) bulkimport.ChunkFacts {
	t.Helper()
	switch e := ev.(type) {
	case integrationevents.ProductsImportedV1:
		return e.ChunkFacts
	case integrationevents.BatchesImportedV1:
		return e.ChunkFacts
	}
	t.Fatalf("not a chunk event: %T", ev)
	return bulkimport.ChunkFacts{}
}

// heldKeys is the source keys a chunk held, in order.
func heldKeys(f bulkimport.ChunkFacts) []string {
	var out []string
	for _, h := range f.Holds {
		out = append(out, h.SourceKey)
	}
	return out
}

// fakeSuppliers answers the supplier facts of a fixed list; keys maps the source keys suppliers landed
// under to their ids.
type fakeSuppliers struct {
	list []command.SupplierFact
	keys map[string]string
}

func newFakeSuppliers(list ...command.SupplierFact) *fakeSuppliers {
	return &fakeSuppliers{list: list, keys: map[string]string{}}
}

func (s *fakeSuppliers) Facts(_ context.Context, _ tenant.ID, ask command.SupplierFactsAsk) (command.SupplierFactSet, error) {
	out := command.SupplierFactSet{ByKey: map[string]command.SupplierFact{}, ByName: map[string]command.SupplierFact{}}
	for _, f := range s.list {
		for _, k := range ask.Keys {
			if s.keys[k] == f.ID {
				out.ByKey[k] = f
			}
		}
		for _, n := range ask.Names {
			if strings.EqualFold(strings.TrimSpace(n), f.Name) {
				out.ByName[n] = f
			}
		}
	}
	return out, nil
}

// fakeEvents keeps the events a chunk enqueued.
type fakeEvents struct{ got []integrationevents.Event }

func (e *fakeEvents) EnqueueInTx(_ context.Context, events ...integrationevents.Event) error {
	e.got = append(e.got, events...)
	return nil
}

func states(res bulkimport.LandingResult) []bulkimport.State {
	out := make([]bulkimport.State, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, r.State)
	}
	return out
}
