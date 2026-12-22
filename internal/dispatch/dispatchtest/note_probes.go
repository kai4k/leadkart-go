// Package dispatchtest holds Dispatch probes and forced states for tests in other packages.
//
// Every function goes through a shipped [db.Queries] method inside the tenant-scoped
// transaction the caller holds, so a test never writes SQL.
package dispatchtest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
)

// NoteByID is the consignment note row.
func NoteByID(ctx context.Context, tx pgx.Tx, noteID string) (db.DispatchConsignmentNote, error) {
	id, err := pgconv.ParseUUID("note id", noteID)
	if err != nil {
		return db.DispatchConsignmentNote{}, err
	}
	n, err := db.New(tx).GetConsignmentNoteByID(ctx, id)
	if err != nil {
		return db.DispatchConsignmentNote{}, fmt.Errorf("read note %s: %w", noteID, err)
	}
	return n, nil
}

// NoteOfOrder is the order's consignment note; found is false while there is none.
func NoteOfOrder(ctx context.Context, tx pgx.Tx, orderID string) (note db.DispatchConsignmentNote, found bool, err error) {
	id, err := pgconv.ParseUUID("order id", orderID)
	if err != nil {
		return note, false, err
	}
	note, err = db.New(tx).GetConsignmentNoteByOrderID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return note, false, nil
	}
	return note, err == nil, err
}

// BackdateDispatchRequest moves a note's dispatch request back by d, as if the saga had not
// answered for that long: the shipped read-modify-write (GetConsignmentNoteByIDForUpdate,
// UpdateConsignmentNoteState) with every other column carried across.
func BackdateDispatchRequest(ctx context.Context, tx pgx.Tx, noteID string, d time.Duration) error {
	id, err := pgconv.ParseUUID("note id", noteID)
	if err != nil {
		return err
	}
	q := db.New(tx)
	n, err := q.GetConsignmentNoteByIDForUpdate(ctx, id)
	if err != nil {
		return fmt.Errorf("read note %s: %w", noteID, err)
	}
	return q.UpdateConsignmentNoteState(ctx, db.UpdateConsignmentNoteStateParams{
		ID:                              n.ID,
		Status:                          n.Status,
		DocketNumber:                    n.DocketNumber,
		DispatchedAt:                    n.DispatchedAt,
		InTransitAt:                     n.InTransitAt,
		DeliveredAt:                     n.DeliveredAt,
		FailedAt:                        n.FailedAt,
		FailureReason:                   n.FailureReason,
		DispatchAttemptID:               n.DispatchAttemptID,
		DispatchRequestedAt:             pgconv.PgRequiredTimestamp(time.Now().Add(-d)),
		DispatchRequestedBy:             n.DispatchRequestedBy,
		DispatchFailureCode:             n.DispatchFailureCode,
		DispatchFailedAt:                n.DispatchFailedAt,
		CarrierName:                     n.CarrierName,
		BoxCount:                        n.BoxCount,
		WeightGrams:                     n.WeightGrams,
		ExpectedDeliveryAt:              n.ExpectedDeliveryAt,
		PackedAt:                        n.PackedAt,
		WithdrawnAt:                     n.WithdrawnAt,
		PendingRepackPackedAt:           n.PendingRepackPackedAt,
		PendingRepackCarrierName:        n.PendingRepackCarrierName,
		PendingRepackBoxCount:           n.PendingRepackBoxCount,
		PendingRepackWeightGrams:        n.PendingRepackWeightGrams,
		PendingRepackExpectedDeliveryAt: n.PendingRepackExpectedDeliveryAt,
		PendingRepackByMembershipID:     n.PendingRepackByMembershipID,
	})
}
