//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

// GST 2.0: a material at the 40% slab is stored and read back (the column's bound follows the highest
// slab, migration 20261130080006).
func TestMaterialRepository_StoresTheFortyPercentSlab(t *testing.T) {
	repo := adapters.NewMaterialRepository(purchasePool(t), pg.NewTransactor(purchasePool(t)))
	tid := tenant.ID(ids.NewV7().String())
	m, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: tid, Actor: membership.ID(ids.NewV7().String()),
		Details: material.Details{Name: "Gift tin", Unit: "nos", HSN: "7310", GSTRateBps: 4000}, Now: time.Now().UTC()})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), m))
	got, err := repo.GetByID(t.Context(), tid, m.ID())
	require.NoError(t, err)
	require.Equal(t, 4000, got.Details().GSTRateBps)
}
