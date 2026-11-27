// Package documentnumbertest provides the in-memory FakeAllocator implementing
// [documentnumber.Allocator]. TDL canon: per-primitive fakes live in <primitive>test/.
package documentnumbertest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// FakeAllocator counts per (tenant, kind) from 1. Use one per test; it has no locking.
type FakeAllocator struct {
	last map[string]int64
	// Err, when set, is returned by every Allocate (a database that is down).
	Err error
}

// NewFakeAllocator returns an empty allocator.
func NewFakeAllocator() *FakeAllocator { return &FakeAllocator{last: map[string]int64{}} }

var _ documentnumber.Allocator = (*FakeAllocator)(nil)

// Allocate satisfies [documentnumber.Allocator].
func (f *FakeAllocator) Allocate(_ context.Context, tenantID tenant.ID, kind documentnumber.Kind) (int64, error) {
	if f.Err != nil {
		return 0, f.Err
	}
	key := tenantID.String() + "|" + kind.String()
	f.last[key]++
	return f.last[key], nil
}
