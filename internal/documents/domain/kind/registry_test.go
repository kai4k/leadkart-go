package kind_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

func TestRegistry_Entry(t *testing.T) {
	t.Parallel()
	r := kind.Registry{kind.Invoice: {Slug: kind.Invoice}}
	got, err := r.Entry("invoice")
	require.NoError(t, err)
	assert.Equal(t, kind.Invoice, got.Slug)

	_, err = r.Entry("Invoice")
	require.ErrorIs(t, err, kind.ErrUnknown)
}

func TestRegistry_EveryRegisteredEntryIsComplete(t *testing.T) {
	t.Parallel()
	var incomplete []kind.Slug
	for slug, e := range kind.Registered() {
		if e.Slug != slug || !e.Complete() {
			incomplete = append(incomplete, slug)
		}
	}
	assert.Empty(t, incomplete)
	assert.False(t, kind.Entry{Slug: kind.Invoice, Title: "Invoice"}.Complete())
}

func TestRegistry_ThePurchaseDocumentsAndTheDepositSlip(t *testing.T) {
	t.Parallel()
	for slug, want := range map[kind.Slug]struct {
		permission   string
		configurable bool
	}{
		kind.PurchaseOrder:  {"purchase.orders.read", false},
		kind.DebitNote:      {"purchase.bills.read", true},
		kind.JobWorkChallan: {"purchase.jobwork.read", true},
		kind.DepositSlip:    {"orders.cheques.reconcile", false},
	} {
		e, err := kind.Registered().Entry(string(slug))
		require.NoError(t, err)
		assert.Equal(t, want.permission, e.ReadPermission, slug)
		assert.Equal(t, want.configurable, e.LabelsConfigurable, slug)
		assert.Empty(t, e.LeadScope, slug)
	}
}
