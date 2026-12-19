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
		Details: material.Details{Name: "  Carton 10x10  ", Unit: "nos", HSN: "4819", GSTRateBps: 1800, ReorderLevel: 500}, Now: now})
	require.NoError(t, err)
	return m
}

// GST 2.0 (22 Sept 2025): a material's rate is one of the slabs 0, 5, 18 and 40%; a retired slab
// (12%, 28%) or any other value is refused, on create and on edit.
func TestNew_RateIsAGSTSlab(t *testing.T) {
	t.Parallel()
	for rate, ok := range map[int]bool{0: true, 500: true, 1800: true, 4000: true, 1200: false, 2800: false, 4001: false, -1: false} {
		_, err := material.New(material.NewInput{ID: material.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()), Actor: actor,
			Details: material.Details{Name: "Carton", Unit: "nos", GSTRateBps: rate}, Now: now})
		if ok {
			require.NoError(t, err, "rate %d", rate)
		} else {
			require.ErrorIs(t, err, material.ErrInvalid, "rate %d", rate)
		}
	}
	m := carton(t)
	require.ErrorIs(t, m.Update(material.Details{Name: "Carton", Unit: "nos", GSTRateBps: 1200}, now), material.ErrInvalid)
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

// A goods receipt accepted while the material was active completes even if it was deactivated since: the
// confirmation of a pending receipt cannot refuse (design X4E §3).
func TestMaterial_ApplyPostedReceiptOnAnInactiveMaterial(t *testing.T) {
	t.Parallel()
	m := carton(t)
	require.NoError(t, m.Deactivate(now))
	m.PullMovements()
	require.ErrorIs(t, m.Apply(material.MovementReceipt, 100, "GRN-0001", actor, ids.NewV7().String(), now), material.ErrInactive, "the ordinary step still refuses")

	move := ids.NewV7().String()
	require.NoError(t, m.ApplyPostedReceipt(100, "GRN-0001", actor, move, now))
	require.EqualValues(t, 100, m.OnHand())
	require.False(t, m.IsActive(), "the material stays inactive")
	got := m.PullMovements()
	require.Len(t, got, 1)
	require.Equal(t, material.MovementReceipt, got[0].Kind)
	require.Equal(t, move, got[0].MovementID)
	require.EqualValues(t, 100, got[0].OnHandAfter)

	require.ErrorIs(t, m.ApplyPostedReceipt(0, "GRN-0001", actor, ids.NewV7().String(), now), material.ErrInvalid, "a receipt is positive")
	require.ErrorIs(t, m.ApplyPostedReceipt(-5, "GRN-0001", actor, ids.NewV7().String(), now), material.ErrInvalid)
}

// A cancelled goods receipt takes its cartons back out, deactivated or not; short stock refuses, and the
// undo (a cancellation Inventory refused) puts them back.
func TestMaterial_ReverseReceipt_InactiveStillMovesAndShortIsRefused(t *testing.T) {
	t.Parallel()
	m := carton(t)
	require.NoError(t, m.Apply(material.MovementReceipt, 100, "GRN-0001", actor, ids.NewV7().String(), now))
	require.NoError(t, m.Deactivate(now))
	m.PullMovements()
	require.ErrorIs(t, m.ReverseReceipt(101, "GRN-0001", actor, ids.NewV7().String(), now), material.ErrInsufficientStock)
	require.ErrorIs(t, m.ReverseReceipt(0, "GRN-0001", actor, ids.NewV7().String(), now), material.ErrInvalid)
	require.Empty(t, m.PullMovements())
	require.NoError(t, m.ReverseReceipt(100, "GRN-0001", actor, ids.NewV7().String(), now))
	require.Zero(t, m.OnHand())
	require.NoError(t, m.UndoReceiptReversal(100, "GRN-0001", actor, ids.NewV7().String(), now))
	require.EqualValues(t, 100, m.OnHand())
	moves := m.PullMovements()
	require.Len(t, moves, 2)
	require.Equal(t, material.MovementReceiptReversal, moves[0].Kind)
	require.EqualValues(t, -100, moves[0].Quantity)
	require.Equal(t, material.MovementReceiptReversalUndone, moves[1].Kind)
	require.False(t, m.IsActive())
}
