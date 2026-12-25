//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

func importedUnder(t *testing.T, tid tenancy.ID, name, key string, importID uuid.UUID) *supplier.Supplier {
	t.Helper()
	s, err := supplier.NewImported(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Operator: uuid.New(),
		Details: supplier.Details{Name: name, Kind: supplier.KindPacking, StateCode: "27"}, Now: supplierImportedAt},
		bulkimport.Origin{ImportID: importID, SourceKey: key})
	require.NoError(t, err)
	return s
}

// registeredOf is the suppliers_registered events of one company in the outbox, in order.
func registeredOf(t *testing.T, tid tenancy.ID) []integrationevents.SuppliersRegisteredV1 {
	t.Helper()
	var out []integrationevents.SuppliersRegisteredV1
	rows := messagingtest.DrainOutbox(t.Context(), t, purchasePool(t))
	for _, r := range messagingtest.RowsForTopic(rows, integrationevents.Topic) {
		var ev integrationevents.SuppliersRegisteredV1
		if err := json.Unmarshal(r.Message.Payload, &ev); err != nil || ev.Items == nil || ev.TenantIDClaim.String() != tid.String() {
			continue
		}
		out = append(out, ev)
	}
	return out
}

// The key is on the supplier row: a second supplier of the key is refused whole, the same key may name a
// supplier of another company, and a supplier made by hand carries none.
func TestSupplierRepository_SourceKeyIsUnique(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	repo := adapters.NewSupplierRepository(pool, pg.NewTransactor(pool))
	ctx := t.Context()
	tid := tenancy.ID(ids.NewV7().String())
	imp := uuid.New()

	first := importedUnder(t, tid, "First Co", "S1", imp)
	require.NoError(t, repo.AddMany(ctx, tid, []*supplier.Supplier{first}))
	got, err := repo.GetByID(ctx, tid, first.ID())
	require.NoError(t, err)
	require.Equal(t, &bulkimport.Origin{ImportID: imp, SourceKey: "S1"}, got.Origin(), "the origin travels on the record")

	twin, fresh := importedUnder(t, tid, "Twin Co", "S1", uuid.New()), importedUnder(t, tid, "Fresh Co", "S2", uuid.New())
	require.ErrorIs(t, repo.AddMany(ctx, tid, []*supplier.Supplier{fresh, twin}), supplier.ErrSourceKeyTaken)
	_, err = repo.GetByID(ctx, tid, fresh.ID())
	require.ErrorIs(t, err, supplier.ErrNotFound, "one statement: nothing of the chunk is written")

	other := tenancy.ID(ids.NewV7().String())
	require.NoError(t, repo.AddMany(ctx, other, []*supplier.Supplier{importedUnder(t, other, "Other Co", "S1", uuid.New())}),
		"a key is unique per company")

	byHand, err := supplier.New(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Actor: memberid.ID(ids.NewV7().String()),
		Details: supplier.Details{Name: "Hand Co", Kind: supplier.KindPacking, StateCode: "27"}, Now: supplierImportedAt})
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, byHand))
	read, err := repo.GetByID(ctx, tid, byHand.ID())
	require.NoError(t, err)
	require.Nil(t, read.Origin())

	keys, err := repo.ListIDsBySourceKeys(ctx, tid, []string{"S1", "S2", "S3"})
	require.NoError(t, err)
	require.Equal(t, map[string]supplier.Keyed{"S1": {ID: first.ID(), ImportID: imp}}, keys, "the key answers its record and the import that landed it")
	none, err := repo.ListIDsBySourceKeys(ctx, tenancy.ID(ids.NewV7().String()), []string{"S1"})
	require.NoError(t, err)
	require.Empty(t, none, "another company's keys are not this one's")
}

// A single supplier's insert and update map the unique keys to the same errors as a chunk's insert.
func TestSupplierRepository_AddAndUpdateRefuseATakenKey(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	repo := adapters.NewSupplierRepository(pool, pg.NewTransactor(pool))
	ctx := t.Context()
	tid := tenancy.ID(ids.NewV7().String())
	const g = "27AAACM1234C1Z5"
	require.NoError(t, repo.Add(ctx, importedSupplier(t, tid, "Live Co", g, false)))
	keyed := importedUnder(t, tid, "Keyed Co", "S1", uuid.New())
	require.NoError(t, repo.Add(ctx, keyed))

	require.ErrorIs(t, repo.Add(ctx, importedUnder(t, tid, "Twin Co", "S1", uuid.New())), supplier.ErrSourceKeyTaken)
	require.ErrorIs(t, repo.Add(ctx, importedSupplier(t, tid, "Twin Co", g, false)), supplier.ErrGSTINTaken)
	require.ErrorIs(t, repo.UpdateByID(ctx, tid, keyed.ID(), func(s *supplier.Supplier) (bool, error) {
		d := s.Details()
		d.GSTIN = g
		return true, s.Update(d, supplierImportedAt)
	}), supplier.ErrGSTINTaken)
}

// A chunk's Registered events leave as one batched event; a supplier made by hand as one of one item.
func TestSupplierRepository_AddManyDrainsOneRegisteredEvent(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	repo := adapters.NewSupplierRepository(pool, pg.NewTransactor(pool))
	ctx := t.Context()
	tid := tenancy.ID(ids.NewV7().String())
	imp := uuid.New()
	a, b, c := importedUnder(t, tid, "A Co", "A", imp), importedUnder(t, tid, "B Co", "B", imp), importedUnder(t, tid, "C Co", "C", imp)
	require.NoError(t, repo.AddMany(ctx, tid, []*supplier.Supplier{a, b, c}))

	evs := registeredOf(t, tid)
	require.Len(t, evs, 1, "one event for the chunk, never one per supplier")
	require.Equal(t, "import", evs[0].Source)
	require.Equal(t, imp, evs[0].ImportID)
	require.Len(t, evs[0].Items, 3)
	require.Equal(t, a.ID().String(), evs[0].Items[0].SupplierID.String())
	require.Equal(t, "packing", evs[0].Items[0].Kind)

	byHand, err := supplier.New(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Actor: memberid.ID(ids.NewV7().String()),
		Details: supplier.Details{Name: "Hand Co", Kind: supplier.KindPacking, StateCode: "27"}, Now: supplierImportedAt})
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, byHand))
	evs = registeredOf(t, tid)
	require.Len(t, evs, 2)
	require.Equal(t, "manual", evs[1].Source)
	require.Len(t, evs[1].Items, 1)
	require.Zero(t, evs[1].ImportID)
}

// The terms of the suppliers asked come in one read; an id of another company is not answered.
func TestSupplierRepository_ListPaymentTermsByIDs(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	repo := adapters.NewSupplierRepository(pool, pg.NewTransactor(pool))
	ctx := t.Context()
	tid := tenancy.ID(ids.NewV7().String())
	s := importedUnder(t, tid, "Terms Co", "T1", uuid.New())
	require.NoError(t, repo.AddMany(ctx, tid, []*supplier.Supplier{s}))

	got, err := repo.ListPaymentTermsByIDs(ctx, tid, []supplier.ID{s.ID(), supplier.ID(ids.NewV7().String())})
	require.NoError(t, err)
	require.Equal(t, map[supplier.ID]supplier.PaymentTerms{s.ID(): {Days: s.Details().PaymentTermsDays, MSME: s.Details().MSMECategory}}, got)

	other, err := repo.ListPaymentTermsByIDs(ctx, tenancy.ID(ids.NewV7().String()), []supplier.ID{s.ID()})
	require.NoError(t, err)
	require.Empty(t, other)
}
