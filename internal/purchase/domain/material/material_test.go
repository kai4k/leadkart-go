package material_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

var (
	now   = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	actor = membership.ID(ids.NewV7().String())
)

func carton(t *testing.T) *material.Material {
	t.Helper()
	m, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()), Actor: actor,
		Details: material.Details{Name: "  Carton 10x10  ", Unit: "nos", HSN: "4819", GSTRateBps: 1200, ReorderLevel: 500}, Now: now})
	require.NoError(t, err)
	return m
}

func TestNew(t *testing.T) {
	t.Parallel()
	m := carton(t)
	require.Equal(t, "Carton 10x10", m.Details().Name)
	require.Equal(t, "carton 10x10", m.NameKey())
	require.Zero(t, m.OnHand())
	_, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()), Actor: actor,
		Details: material.Details{Name: "", Unit: "nos"}, Now: now})
	require.ErrorIs(t, err, material.ErrInvalid)
}

func TestApply_LedgerAndQuantity(t *testing.T) {
	t.Parallel()
	m := carton(t)
	m.PullEvents()
	require.NoError(t, m.Apply(material.MovementReceipt, 1000, "GRN-0001", actor, "mv1", now))
	require.NoError(t, m.Apply(material.MovementJobWorkOut, -400, "JW-0001", actor, "mv2", now))
	require.EqualValues(t, 600, m.OnHand())
	ms := m.PullMovements()
	require.Len(t, ms, 2)
	require.EqualValues(t, 1000, ms[0].OnHandAfter)
	require.EqualValues(t, 600, ms[1].OnHandAfter)
	require.Empty(t, m.PullMovements())
	require.Len(t, m.PullEvents(), 2)
}

func TestApply_Refusals(t *testing.T) {
	t.Parallel()
	m := carton(t)
	require.ErrorIs(t, m.Apply(material.MovementJobWorkOut, -1, "", actor, "x", now), material.ErrInsufficientStock)
	require.ErrorIs(t, m.Apply(material.MovementReceipt, 0, "", actor, "x", now), material.ErrInvalid)
	require.ErrorIs(t, m.Apply(material.MovementReceipt, -5, "", actor, "x", now), material.ErrInvalid, "a receipt adds")
	require.ErrorIs(t, m.Apply(material.MovementJobWorkOut, 5, "", actor, "x", now), material.ErrInvalid, "a send removes")
	require.ErrorIs(t, m.Apply("bogus", 5, "", actor, "x", now), material.ErrInvalid)
	require.Zero(t, m.OnHand())
	require.Empty(t, m.PullMovements(), "a refused movement queues nothing")
	require.NoError(t, m.Deactivate(now))
	require.ErrorIs(t, m.Apply(material.MovementReceipt, 5, "", actor, "x", now), material.ErrInactive)
}
