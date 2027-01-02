//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

// GST 2.0: a material at the 40% slab is stored and read back (the column takes the slabs, migration
// 20261130080007).
func TestMaterialRepository_StoresTheFortyPercentSlab(t *testing.T) {
	t.Parallel()
	repo := adapters.NewMaterialRepository(purchasePool(t), pg.NewTransactor(purchasePool(t)))
	tid := tenancy.ID(ids.NewV7().String())
	m, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: tid, Actor: memberid.ID(ids.NewV7().String()),
		Details: material.Details{Name: "Gift tin", Unit: "nos", HSN: "7310", GSTRateBps: 4000}, Now: time.Now().UTC()})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), m))
	got, err := repo.GetByID(t.Context(), tid, m.ID())
	require.NoError(t, err)
	require.Equal(t, 4000, got.Details().GSTRateBps)
}

// A material name is taken once per company, whatever its case, on Add and on rename; another company may
// use it.
// SQL-contract: the unique key materials_tenant_id_name_key_key raises the 23505 the repository maps to material.ErrNameTaken.
func TestMaterialRepository_TheNameIsUniquePerCompany(t *testing.T) {
	t.Parallel()
	repo := adapters.NewMaterialRepository(purchasePool(t), pg.NewTransactor(purchasePool(t)))
	tid, other := tenancy.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String())
	add := func(tid tenancy.ID, name string) (material.ID, error) {
		t.Helper()
		m, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: tid, Actor: memberid.ID(ids.NewV7().String()),
			Details: material.Details{Name: name, Unit: "nos", HSN: "7310", GSTRateBps: 1800}, Now: time.Now().UTC()})
		require.NoError(t, err)
		return m.ID(), repo.Add(t.Context(), m)
	}
	_, err := add(tid, "Gift tin")
	require.NoError(t, err)
	_, err = add(tid, "GIFT TIN")
	require.ErrorIs(t, err, material.ErrNameTaken)
	_, err = add(other, "Gift tin")
	require.NoError(t, err)

	second, err := add(tid, "Carton")
	require.NoError(t, err)
	err = repo.UpdateByID(t.Context(), tid, second, func(m *material.Material) (bool, error) {
		return true, m.Update(material.Details{Name: "Gift tin", Unit: "nos", HSN: "7310", GSTRateBps: 1800}, time.Now().UTC())
	})
	require.ErrorIs(t, err, material.ErrNameTaken)
}

// Packing material already on order up to its level is left out before the limit takes its rows.
func TestReorderReader_MaterialsCountWhatIsOnOrder(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	repo := adapters.NewMaterialRepository(pool, pg.NewTransactor(pool))
	reader := adapters.ReorderReader{Reader: adapters.NewReader(pool, pg.NewTransactor(pool))}
	tid := tenancy.ID(ids.NewV7().String())
	add := func(name string) string {
		t.Helper()
		m, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: tid, Actor: memberid.ID(ids.NewV7().String()),
			Details: material.Details{Name: name, Unit: "nos", HSN: "7310", GSTRateBps: 1800, ReorderLevel: 10}, Now: time.Now().UTC()})
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), m))
		return m.ID().String()
	}
	covered, short := add("Box"), add("Carton")

	got, err := reader.MaterialsBelowReorder(t.Context(), tid, map[string]int64{covered: 10, short: 9}, 1)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, short, got[0].ItemID)
}

// A picker finds a material past its first page by the start of the name.
func TestMaterialReader_OptionsStartWithTheTypedName(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	repo := adapters.NewMaterialRepository(pool, pg.NewTransactor(pool))
	reader := adapters.MaterialReader{Reader: adapters.NewReader(pool, pg.NewTransactor(pool))}
	tid := tenancy.ID(ids.NewV7().String())
	for _, name := range []string{"Carton 10x10", "Zinc  Foil"} {
		m, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: tid, Actor: memberid.ID(ids.NewV7().String()),
			Details: material.Details{Name: name, Unit: "nos", HSN: "7310", GSTRateBps: 1800}, Now: time.Now().UTC()})
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), m))
	}
	got, err := reader.Options(t.Context(), tid, "ZINC foil", 1)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "Zinc  Foil", got[0].Name)
}
