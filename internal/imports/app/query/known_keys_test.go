package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/sourcekey"
)

// keysAsked is a source-key ledger that remembers the keys it was asked for.
type keysAsked struct{ asked *[]string }

func (keysAsked) AddAll(context.Context, tenant.ID, []sourcekey.Key) error { return nil }

func (k keysAsked) GetByKeys(_ context.Context, _ tenant.ID, _ string, keys []string) ([]sourcekey.Key, error) {
	*k.asked = append(*k.asked, keys...)
	return nil, nil
}

// A key no ledger can hold (blank, over 200 runes, holding U+0000) is never read: Triage makes its row
// to fix, and Postgres would refuse the NUL in the query.
func TestKnownKeys_AsksOnlyForKeysTheLedgerCanHold(t *testing.T) {
	t.Parallel()
	var asked []string
	h := query.NewKnownKeysHandler(keysAsked{asked: &asked})
	_, err := h.Handle(t.Context(), query.KnownKeysQuery{TenantID: "0190d000-0000-7000-8000-0000000000aa", Kind: bulkimport.KindSuppliers,
		Keys: []string{"S1", "S\x002", " ", "S3"}})
	require.NoError(t, err)
	require.Equal(t, []string{"S1", "S3"}, asked)

	asked = nil
	_, err = h.Handle(t.Context(), query.KnownKeysQuery{TenantID: "0190d000-0000-7000-8000-0000000000aa", Kind: bulkimport.KindSuppliers,
		Keys: []string{"S\x002"}})
	require.NoError(t, err)
	require.Empty(t, asked, "no key left to ask for: no read")
}
