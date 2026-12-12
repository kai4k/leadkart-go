package openingpayable_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

func TestOpeningPayable_NewImportedRecordsPosted(t *testing.T) {
	t.Parallel()
	origin := bulkimport.Origin{ImportID: uuid.New(), SourceKey: "OB-17"}
	in := input()
	o, err := openingpayable.NewImported(in, origin)
	require.NoError(t, err)
	require.Equal(t, origin.ImportID.String(), o.ImportID(), "the origin names the import")
	require.Equal(t, &origin, o.Origin())
	evs := o.PullEvents()
	require.Len(t, evs, 1)
	got, ok := evs[0].(openingpayable.Registered)
	require.True(t, ok, "%T", evs[0])
	require.Equal(t, o.ID(), got.PayableID)
	require.Equal(t, in.TenantID, got.TenantID)
	require.Equal(t, in.SupplierID, got.SupplierID)
	require.Equal(t, in.OpenPaise, got.OpenPaise)
	require.Equal(t, &origin, got.Origin)
	require.Empty(t, o.PullEvents(), "drained once")
}

func TestOpeningPayable_NewImportedRefusesAnOriginNoKeyCanHold(t *testing.T) {
	t.Parallel()
	_, err := openingpayable.NewImported(input(), bulkimport.Origin{})
	require.ErrorIs(t, err, openingpayable.ErrInvalid)
}

func TestOpeningPayable_NewRecordsPostedWithNoOrigin(t *testing.T) {
	t.Parallel()
	o, err := openingpayable.New(input())
	require.NoError(t, err)
	require.Nil(t, o.Origin())
	evs := o.PullEvents()
	require.Len(t, evs, 1)
	got, ok := evs[0].(openingpayable.Registered)
	require.True(t, ok, "%T", evs[0])
	require.Nil(t, got.Origin)
}

func TestOpeningPayable_ApplyPaymentRecordsNothing(t *testing.T) {
	t.Parallel()
	o, err := openingpayable.New(input(open(250000)))
	require.NoError(t, err)
	o.PullEvents()
	require.NoError(t, o.ApplyPayment(1000, input().Now))
	require.Empty(t, o.PullEvents(), "the allocating payment's own event is this change's event")
}
