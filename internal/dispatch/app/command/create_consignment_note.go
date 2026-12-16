// Package command holds Dispatch CQRS command handlers.
//
// Per TDL Wild Workouts canonical layout: each handler is a concrete
// struct with a single Handle method. Handlers aggregate as fields on
// the [app.Application] facade; ports + subscribers call
// `app.Commands.X.Handle(...)`.
//
// Boundary discipline (ADR 0047): handlers depend on domain repository
// INTERFACES + a handful of cross-cutting infra interfaces
// (pg.UnitOfWork). No pgx, no pgxpool, no concrete adapter struct.
package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CreateConsignmentNoteCommand drives a fresh pending ConsignmentNote
// slot creation. Typically called from the OrderPacked subscriber
// (one slot per packed order) but also reachable via a manual HTTP
// route for operator-driven creation.
type CreateConsignmentNoteCommand struct {
	TenantID tenant.ID
	OrderID  consignmentnote.OrderID
	// CustomerLeadID is the order's customer lead: the packed event carries it, and the HTTP route
	// reads it with the order lookup it already makes. The note keeps it so its lead scope is its own
	// column (ADR 0076 N-9, RG2-I2).
	CustomerLeadID        consignmentnote.LeadID
	CarrierName           string
	BoxCount              int32
	WeightGrams           int64
	ExpectedDeliveryAt    *time.Time
	CreatedByMembershipID membership.ID
	// RulesJudgedAt is the moment the pack rules (a delivery date not in the
	// past) are judged at. The packed-event path sets it to the moment the order
	// was packed: Orders accepted the pack then, and the worker may consume the
	// event any time later (an outage, a backlog, a dead-letter replay), so
	// judging against the worker's clock would refuse a valid pack forever. Zero
	// (the HTTP create route, which has no pack moment) means now.
	RulesJudgedAt time.Time
	// PackedAt is the pack the note serves (the packed event's moment). Zero (the HTTP create route) is a pack of now
	// that never refreshes an existing note.
	PackedAt time.Time
}

// CreateConsignmentNoteResult tells the subscriber whether the row
// already existed (idempotency hit on retry) or was freshly inserted, and
// whether a newer pack refreshed the existing note (Repacked) or was recorded on a dispatching note, to be applied if
// its attempt fails (RepackRecorded).
type CreateConsignmentNoteResult struct {
	ConsignmentNoteID consignmentnote.ID
	AlreadyExisted    bool
	Repacked          bool
	RepackRecorded    bool
}

// CreateConsignmentNoteHandler runs the create flow inside a UoW tx.
// Idempotent via the partial-unique invariant on (tenant_id, order_id)
// — replay returns AlreadyExisted=true. The pack it serves is compared with the
// order's recorded reopen and with the existing note's pack (apply credit plan 2 T8,
// F7): the reopen and the pack reach Dispatch in either order, so the note is
// decided by the stored times, never by arrival.
type CreateConsignmentNoteHandler struct {
	uow           pg.UnitOfWork
	notes         consignmentnote.Repository
	lock          consignmentnote.OrderNotesLocker
	reopens       consignmentnote.ReopenRepository
	cancellations consignmentnote.CancellationRepository
	now           func() time.Time
	newID         func() consignmentnote.ID
}

// NewCreateConsignmentNoteHandler wires the handler.
func NewCreateConsignmentNoteHandler(
	uow pg.UnitOfWork,
	notes consignmentnote.Repository,
	lock consignmentnote.OrderNotesLocker,
	reopens consignmentnote.ReopenRepository,
	cancellations consignmentnote.CancellationRepository,
	now func() time.Time,
	newID func() consignmentnote.ID,
) CreateConsignmentNoteHandler {
	if now == nil || lock == nil || reopens == nil || cancellations == nil {
		panic("command: NewCreateConsignmentNoteHandler now, the order's note lock, the reopen record and the cancel record required")
	}
	return CreateConsignmentNoteHandler{uow: uow, notes: notes, lock: lock, reopens: reopens, cancellations: cancellations, now: now, newID: newID}
}

// Handle executes the create flow, in one transaction that first takes the order's note lock, then reads its latest reopen:
//
//   - no note yet: an order whose cancel was recorded (it reached Dispatch first) gets the note failed; a pack older
//     than the order's recorded reopen creates it withdrawn (the reopen reached Dispatch first); any other pack creates
//     it pending, serving that pack;
//   - a note: a pack newer than the note's refreshes a pending, withdrawn or dispatch_failed note to pending with the
//     pack's carrier, boxes, weight and delivery date (withdrawn again at once when the order's recorded
//     reopen is after that pack); a newer pack of a dispatching note is
//     recorded on it and applied if the attempt fails (T8 re-review 2: a stored fact, nothing is retried); an older or
//     equal pack (a redelivery), a note past dispatch, or the HTTP route (no pack moment), answers AlreadyExisted and
//     changes nothing.
func (h CreateConsignmentNoteHandler) Handle(
	ctx context.Context, cmd CreateConsignmentNoteCommand,
) (CreateConsignmentNoteResult, error) {
	if cmd.TenantID == "" {
		return CreateConsignmentNoteResult{}, errors.New("create consignment note: tenant_id required")
	}
	if cmd.OrderID.IsZero() {
		return CreateConsignmentNoteResult{}, errors.New("create consignment note: order_id required")
	}

	var result CreateConsignmentNoteResult
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.lock.LockOrderNotes(ctx, cmd.TenantID, cmd.OrderID); err != nil { // before any note row lock
			return fmt.Errorf("lock the order's notes: %w", err)
		}
		reopenedAt, reopened, err := h.reopens.GetByOrderID(ctx, cmd.TenantID, cmd.OrderID)
		if err != nil {
			return fmt.Errorf("load the order's reopen: %w", err)
		}
		// Natural-key precheck: a ConsignmentNote already exists for this order → AlreadyExisted=true (refreshed by a
		// newer pack). The subscriber ACKs the duplicate.
		existing, err := h.notes.GetByOrderID(ctx, cmd.TenantID, cmd.OrderID)
		switch {
		case err == nil:
			result, err = h.repack(ctx, cmd, existing.ID(), reopenedAt, reopened)
			return err
		case errors.Is(err, consignmentnote.ErrNotFound):
			// fall through to insert
		default:
			return fmt.Errorf("load consignment note: %w", err)
		}

		cn, err := consignmentnote.New(consignmentnote.NewInput{
			ID:                    h.newID(),
			TenantID:              cmd.TenantID,
			OrderID:               cmd.OrderID,
			CustomerLeadID:        cmd.CustomerLeadID,
			CarrierName:           cmd.CarrierName,
			BoxCount:              cmd.BoxCount,
			WeightGrams:           cmd.WeightGrams,
			ExpectedDeliveryAt:    cmd.ExpectedDeliveryAt,
			CreatedByMembershipID: cmd.CreatedByMembershipID,
			Now:                   h.now(),
			RulesJudgedAt:         cmd.RulesJudgedAt,
			PackedAt:              cmd.PackedAt,
		})
		if err != nil {
			return fmt.Errorf("construct: %w", err)
		}
		if err := h.settleNew(ctx, cmd, cn, reopenedAt, reopened); err != nil {
			return err
		}
		if err := h.notes.Add(ctx, cn); err != nil {
			// Concurrent insert won the race — re-load + treat as
			// "already existed" so the subscriber ACKs cleanly.
			if errors.Is(err, consignmentnote.ErrAlreadyExistsForOrder) {
				if existing, gerr := h.notes.GetByOrderID(ctx, cmd.TenantID, cmd.OrderID); gerr == nil {
					result.ConsignmentNoteID = existing.ID()
					result.AlreadyExisted = true
					return nil
				}
			}
			return fmt.Errorf("add: %w", err)
		}
		result.ConsignmentNoteID = cn.ID()
		return nil
	})
	if err != nil {
		return CreateConsignmentNoteResult{}, err
	}
	return result, nil
}

// repack answers a pack for an order whose note exists: a pack event newer than the note's pack refreshes it; the HTTP
// route (no pack moment) and an older or equal pack leave it as it is. A refreshed note then meets the order's recorded
// reopen (review important 1): a reopen after this pack (it reached Dispatch first, finding the note already withdrawn)
// withdraws the refreshed note again, so a late pack never revives a note for an order back at quotation. A newer pack
// that finds the note dispatching is recorded on it (T8 re-review 2) and applied when the attempt fails.
func (h CreateConsignmentNoteHandler) repack(
	ctx context.Context, cmd CreateConsignmentNoteCommand, id consignmentnote.ID, reopenedAt time.Time, reopened bool,
) (CreateConsignmentNoteResult, error) {
	result := CreateConsignmentNoteResult{ConsignmentNoteID: id, AlreadyExisted: true}
	if cmd.PackedAt.IsZero() {
		return result, nil
	}
	err := h.notes.UpdateByID(ctx, cmd.TenantID, id, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		moved, err := cn.Repack(consignmentnote.Repack{
			CarrierName: cmd.CarrierName, BoxCount: cmd.BoxCount, WeightGrams: cmd.WeightGrams, ExpectedDeliveryAt: cmd.ExpectedDeliveryAt,
			PackedAt: cmd.PackedAt, RulesJudgedAt: cmd.RulesJudgedAt, By: cmd.CreatedByMembershipID,
		})
		if err != nil || !moved {
			return false, err
		}
		if cn.Status() == consignmentnote.StatusDispatching {
			result.RepackRecorded = true // the running attempt keeps the note; the fail answer applies the pack
			return true, nil
		}
		result.Repacked = true
		if reopened {
			cn.Withdraw(reopenedAt) // only when this pack is before the recorded reopen
		}
		return true, nil
	})
	if err != nil {
		return CreateConsignmentNoteResult{}, fmt.Errorf("repack: %w", err)
	}
	return result, nil
}

// settleNew decides a new note by the order's records, read under the order's note lock: an order whose cancel was
// recorded before the note existed gets the note failed, as the cancel would have made it (review minor 3: the cancel
// wins over a reopen); otherwise a pack older than the recorded reopen lands withdrawn.
func (h CreateConsignmentNoteHandler) settleNew(
	ctx context.Context, cmd CreateConsignmentNoteCommand, cn *consignmentnote.ConsignmentNote, reopenedAt time.Time, reopened bool,
) error {
	cancel, cancelled, err := h.cancellations.GetByOrderID(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return fmt.Errorf("load the order's cancel: %w", err)
	}
	if cancelled {
		if err := cn.CancelForOrder(cancel.Reason, cancel.By, h.now()); err != nil {
			return fmt.Errorf("fail the cancelled order's note: %w", err)
		}
		return nil
	}
	if reopened {
		cn.Withdraw(reopenedAt) // a pack older than the recorded reopen: the note lands withdrawn
	}
	return nil
}
