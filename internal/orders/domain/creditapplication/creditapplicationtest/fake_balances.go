package creditapplicationtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
)

// FakeBalances is the in-memory [creditapplication.BalanceReader]: what each document owes, by its ref. A ref not in
// Docs is absent from the answer, as the adapter leaves out a document with no receivable. One fake per test.
type FakeBalances struct {
	// Docs is what each document owes, by its ref.
	Docs map[creditapplication.DocRef]creditapplication.Balance
	// Reads counts the Balances calls.
	Reads int
}

// NewFakeBalances returns a reader of no documents.
func NewFakeBalances() *FakeBalances {
	return &FakeBalances{Docs: map[creditapplication.DocRef]creditapplication.Balance{}}
}

var _ creditapplication.BalanceReader = (*FakeBalances)(nil)

// Put stores what a document owes, keyed by its ref.
func (f *FakeBalances) Put(b creditapplication.Balance) { f.Docs[b.Ref] = b }

// Balances satisfies [creditapplication.BalanceReader]: the named documents that are there.
func (f *FakeBalances) Balances(_ context.Context, _ tenant.ID, _ int, refs []creditapplication.DocRef) (map[creditapplication.DocRef]creditapplication.Balance, error) {
	f.Reads++
	out := make(map[creditapplication.DocRef]creditapplication.Balance, len(refs))
	for _, ref := range refs {
		if b, ok := f.Docs[ref]; ok {
			out[ref] = b
		}
	}
	return out, nil
}
