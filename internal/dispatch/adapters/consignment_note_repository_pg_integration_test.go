//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` bound execution.
//
// SQL-contract coverage (ADR 0062, TDL Test Pyramid):
//   - Add → GetByID / GetByOrderID round-trip under RLS.
//   - UpdateByID status transition persists the mutable lifecycle columns.
//   - UNIQUE(tenant_id, order_id) 23505 → ErrAlreadyExistsForOrder.
//

package adapters_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

func newNote(t *testing.T, tenantID tenancy.ID, orderID consignmentnote.OrderID) *consignmentnote.ConsignmentNote {
	t.Helper()
	cn, err := consignmentnote.New(consignmentnote.NewInput{
		ID:                    consignmentnote.ID(ids.NewV7().String()),
		TenantID:              tenantID,
		OrderID:               orderID,
		CustomerLeadID:        consignmentnote.LeadID(ids.NewV7().String()),
		CarrierName:           "BlueDart",
		BoxCount:              3,
		WeightGrams:           4500,
		CreatedByMembershipID: memberid.ID(ids.NewV7().String()),
		Now:                   nowUTC(),
	})
	if err != nil {
		t.Fatalf("new note: %v", err)
	}
	return cn
}

func TestConsignmentNoteRepository_AddGetRoundTrip(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	repo := adapters.NewConsignmentNoteRepository(pool, pg.NewTransactor(pool))

	tenantID := tenancy.ID(ids.NewV7().String())
	orderID := consignmentnote.OrderID(ids.NewV7().String())
	cn := newNote(t, tenantID, orderID)
	if err := repo.Add(t.Context(), cn); err != nil {
		t.Fatalf("add: %v", err)
	}

	byID, err := repo.GetByID(t.Context(), tenantID, cn.ID())
	if err != nil {
		t.Fatalf("get by id: %v", err)
	}
	if byID.OrderID() != orderID || byID.Status() != consignmentnote.StatusPending || byID.CustomerLeadID() != cn.CustomerLeadID() {
		t.Errorf("round-trip mismatch: order=%q status=%q lead=%q", byID.OrderID(), byID.Status(), byID.CustomerLeadID())
	}
	byOrder, err := repo.GetByOrderID(t.Context(), tenantID, orderID)
	if err != nil {
		t.Fatalf("get by order: %v", err)
	}
	if byOrder.ID() != cn.ID() {
		t.Errorf("by-order id mismatch: %q != %q", byOrder.ID(), cn.ID())
	}
}

func TestConsignmentNoteRepository_StatusTransitionPersists(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	repo := adapters.NewConsignmentNoteRepository(pool, pg.NewTransactor(pool))

	tenantID := tenancy.ID(ids.NewV7().String())
	cn := newNote(t, tenantID, consignmentnote.OrderID(ids.NewV7().String()))
	if err := repo.Add(t.Context(), cn); err != nil {
		t.Fatalf("add: %v", err)
	}

	actor, attempt := memberid.ID(ids.NewV7().String()), ids.NewV7().String()
	err := repo.UpdateByID(t.Context(), tenantID, cn.ID(), func(c *consignmentnote.ConsignmentNote) (bool, error) {
		return true, c.RequestDispatch(attempt, "BD-DOCKET-123", actor, nowUTC())
	})
	if err != nil {
		t.Fatalf("request dispatch: %v", err)
	}
	mid, err := repo.GetByID(t.Context(), tenantID, cn.ID())
	if err != nil {
		t.Fatalf("reload dispatching: %v", err)
	}
	if mid.Status() != consignmentnote.StatusDispatching || mid.DispatchAttemptID() != attempt || mid.DispatchRequestedBy() != actor || mid.DispatchRequestedAt() == nil {
		t.Fatalf("dispatching note round trip: status=%q attempt=%q by=%q at=%v", mid.Status(), mid.DispatchAttemptID(), mid.DispatchRequestedBy(), mid.DispatchRequestedAt())
	}
	err = repo.UpdateByID(t.Context(), tenantID, cn.ID(), func(c *consignmentnote.ConsignmentNote) (bool, error) {
		return c.CompleteDispatch(attempt, nowUTC()), nil
	})
	if err != nil {
		t.Fatalf("complete dispatch: %v", err)
	}

	reloaded, err := repo.GetByID(t.Context(), tenantID, cn.ID())
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.Status() != consignmentnote.StatusDispatched {
		t.Errorf("status = %q, want dispatched", reloaded.Status())
	}
	if reloaded.DocketNumber() != "BD-DOCKET-123" {
		t.Errorf("docket = %q, want BD-DOCKET-123", reloaded.DocketNumber())
	}
	if reloaded.DispatchedAt() == nil {
		t.Error("dispatched_at not persisted")
	}
}

func TestConsignmentNoteRepository_DuplicateOrder_Rejected(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	repo := adapters.NewConsignmentNoteRepository(pool, pg.NewTransactor(pool))

	tenantID := tenancy.ID(ids.NewV7().String())
	orderID := consignmentnote.OrderID(ids.NewV7().String())
	if err := repo.Add(t.Context(), newNote(t, tenantID, orderID)); err != nil {
		t.Fatalf("first add: %v", err)
	}
	// Second note for the SAME (tenant, order) → UNIQUE 23505.
	err := repo.Add(t.Context(), newNote(t, tenantID, orderID))
	if !errors.Is(err, consignmentnote.ErrAlreadyExistsForOrder) {
		t.Fatalf("expected ErrAlreadyExistsForOrder, got %v", err)
	}
}

func TestConsignmentNoteRepository_GetByID_NotFound(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	repo := adapters.NewConsignmentNoteRepository(pool, pg.NewTransactor(pool))
	_, err := repo.GetByID(t.Context(), tenancy.ID(ids.NewV7().String()), consignmentnote.ID(ids.NewV7().String()))
	if !errors.Is(err, consignmentnote.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// A failed attempt is kept with its code, and the next attempt clears it: dispatch_failed is not terminal.
func TestConsignmentNoteRepository_FailedAttemptIsKeptAndTriedAgain(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	repo := adapters.NewConsignmentNoteRepository(pool, pg.NewTransactor(pool))
	tenantID := tenancy.ID(ids.NewV7().String())
	cn := newNote(t, tenantID, consignmentnote.OrderID(ids.NewV7().String()))
	if err := repo.Add(t.Context(), cn); err != nil {
		t.Fatalf("add: %v", err)
	}
	actor, first, second := memberid.ID(ids.NewV7().String()), ids.NewV7().String(), ids.NewV7().String()
	update := func(fn func(c *consignmentnote.ConsignmentNote) (bool, error)) {
		t.Helper()
		if err := repo.UpdateByID(t.Context(), tenantID, cn.ID(), fn); err != nil {
			t.Fatalf("update: %v", err)
		}
	}
	update(func(c *consignmentnote.ConsignmentNote) (bool, error) {
		return true, c.RequestDispatch(first, "BD-1", actor, nowUTC())
	})
	update(func(c *consignmentnote.ConsignmentNote) (bool, error) {
		return c.FailDispatch(first, consignmentnote.FailureOrderStockExpired, nowUTC())
	})

	got, err := repo.GetByID(t.Context(), tenantID, cn.ID())
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Status() != consignmentnote.StatusDispatchFailed || got.DispatchFailureCode() != consignmentnote.FailureOrderStockExpired || got.DispatchFailedAt() == nil {
		t.Fatalf("failed attempt: status=%q code=%q at=%v", got.Status(), got.DispatchFailureCode(), got.DispatchFailedAt())
	}

	update(func(c *consignmentnote.ConsignmentNote) (bool, error) {
		return true, c.RequestDispatch(second, "BD-2", actor, nowUTC())
	})
	got, err = repo.GetByID(t.Context(), tenantID, cn.ID())
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Status() != consignmentnote.StatusDispatching || got.DispatchAttemptID() != second || got.DispatchFailureCode() != "" || got.DispatchFailedAt() != nil {
		t.Fatalf("new attempt: status=%q attempt=%q code=%q failedAt=%v", got.Status(), got.DispatchAttemptID(), got.DispatchFailureCode(), got.DispatchFailedAt())
	}
}

// Task 8 re-review 2, the SQL contract: a pack recorded on a dispatching note round-trips through its pending_repack_*
// columns (the delivery date optional), and the failed attempt's note that applies it clears them.
func TestConsignmentNoteRepository_APendingRepackRoundTripsAndIsCleared(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	repo := adapters.NewConsignmentNoteRepository(pool, pg.NewTransactor(pool))
	tenantID := tenancy.ID(ids.NewV7().String())
	cn := newNote(t, tenantID, consignmentnote.OrderID(ids.NewV7().String()))
	if err := repo.Add(t.Context(), cn); err != nil {
		t.Fatalf("add: %v", err)
	}
	actor, attempt := memberid.ID(ids.NewV7().String()), ids.NewV7().String()
	packedAt := cn.PackedAt().Add(2 * time.Hour)
	eta := packedAt.Add(72 * time.Hour)
	update := func(fn func(c *consignmentnote.ConsignmentNote) (bool, error)) {
		t.Helper()
		if err := repo.UpdateByID(t.Context(), tenantID, cn.ID(), fn); err != nil {
			t.Fatalf("update: %v", err)
		}
	}
	update(func(c *consignmentnote.ConsignmentNote) (bool, error) {
		return true, c.RequestDispatch(attempt, "BD-1", actor, nowUTC())
	})
	update(func(c *consignmentnote.ConsignmentNote) (bool, error) {
		return c.Repack(consignmentnote.Repack{CarrierName: "Delhivery", BoxCount: 2, WeightGrams: 900, ExpectedDeliveryAt: &eta, PackedAt: packedAt, By: actor})
	})
	got, err := repo.GetByID(t.Context(), tenantID, cn.ID())
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	p := got.PendingRepack()
	if p == nil || !p.PackedAt.Equal(packedAt) || p.CarrierName != "Delhivery" || p.BoxCount != 2 || p.WeightGrams != 900 ||
		p.ExpectedDeliveryAt == nil || !p.ExpectedDeliveryAt.Equal(eta) || p.By != actor {
		t.Fatalf("pending repack: %+v", p)
	}
	if got.Status() != consignmentnote.StatusDispatching || got.CarrierName() != "BlueDart" {
		t.Fatalf("the running attempt's note changed: status=%q carrier=%q", got.Status(), got.CarrierName())
	}

	update(func(c *consignmentnote.ConsignmentNote) (bool, error) {
		if _, err := c.FailDispatch(attempt, consignmentnote.FailureOrderNotInvoiced, nowUTC()); err != nil {
			return false, err
		}
		return c.ApplyPendingRepack()
	})
	got, err = repo.GetByID(t.Context(), tenantID, cn.ID())
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.PendingRepack() != nil || got.Status() != consignmentnote.StatusPending || !got.PackedAt().Equal(packedAt) || got.CarrierName() != "Delhivery" {
		t.Fatalf("applied: status=%q packedAt=%s carrier=%q pending=%+v", got.Status(), got.PackedAt(), got.CarrierName(), got.PendingRepack())
	}
}

// Another company neither reads nor writes a note by its id or its order.
func TestConsignmentNoteRepository_OtherTenantSeesNothing(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	repo := adapters.NewConsignmentNoteRepository(pool, pg.NewTransactor(pool))

	owner := tenancy.ID(ids.NewV7().String())
	cn := newNote(t, owner, consignmentnote.OrderID(ids.NewV7().String()))
	if err := repo.Add(t.Context(), cn); err != nil {
		t.Fatalf("add: %v", err)
	}

	other := tenancy.ID(ids.NewV7().String())
	if _, err := repo.GetByID(t.Context(), other, cn.ID()); !errors.Is(err, consignmentnote.ErrNotFound) {
		t.Errorf("get by id: %v, want ErrNotFound", err)
	}
	if _, err := repo.GetByOrderID(t.Context(), other, cn.OrderID()); !errors.Is(err, consignmentnote.ErrNotFound) {
		t.Errorf("get by order: %v, want ErrNotFound", err)
	}
	err := repo.UpdateByID(t.Context(), other, cn.ID(), func(n *consignmentnote.ConsignmentNote) (bool, error) {
		t.Error("the update function ran for another company's note")
		return false, nil
	})
	if !errors.Is(err, consignmentnote.ErrNotFound) {
		t.Errorf("update: %v, want ErrNotFound", err)
	}
}

func TestConsignmentNoteRepository_CorrectionPersists(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	repo := adapters.NewConsignmentNoteRepository(pool, pg.NewTransactor(pool))

	tenantID := tenancy.ID(ids.NewV7().String())
	cn := newNote(t, tenantID, consignmentnote.OrderID(ids.NewV7().String()))
	if err := repo.Add(t.Context(), cn); err != nil {
		t.Fatalf("add: %v", err)
	}
	actor, attempt := memberid.ID(ids.NewV7().String()), ids.NewV7().String()
	update := func(mutate func(*consignmentnote.ConsignmentNote) error) {
		t.Helper()
		err := repo.UpdateByID(t.Context(), tenantID, cn.ID(), func(c *consignmentnote.ConsignmentNote) (bool, error) {
			return true, mutate(c)
		})
		if err != nil {
			t.Fatalf("update: %v", err)
		}
	}
	update(func(c *consignmentnote.ConsignmentNote) error {
		return c.RequestDispatch(attempt, "BD-1", actor, nowUTC())
	})
	update(func(c *consignmentnote.ConsignmentNote) error { c.CompleteDispatch(attempt, nowUTC()); return nil })
	update(func(c *consignmentnote.ConsignmentNote) error { return c.MarkDelivered(actor, nowUTC()) })
	update(func(c *consignmentnote.ConsignmentNote) error {
		_, err := c.AmendShipment("DTDC", "DT-9", "wrong courier typed")
		return err
	})
	update(func(c *consignmentnote.ConsignmentNote) error {
		return c.CorrectStatus(consignmentnote.StatusDelivered, "marked delivered by mistake", actor, nowUTC())
	})

	got, err := repo.GetByID(t.Context(), tenantID, cn.ID())
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Status() != consignmentnote.StatusDispatched || got.DeliveredAt() != nil || got.CarrierName() != "DTDC" || got.DocketNumber() != "DT-9" {
		t.Errorf("status=%q deliveredAt=%v carrier=%q docket=%q", got.Status(), got.DeliveredAt(), got.CarrierName(), got.DocketNumber())
	}
	if got.CorrectionReason() != "marked delivered by mistake" {
		t.Errorf("correction reason = %q", got.CorrectionReason())
	}
}
