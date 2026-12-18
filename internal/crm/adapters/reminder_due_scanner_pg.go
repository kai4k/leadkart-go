package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ReminderDueScannerPG is the pgx/sqlc-backed [jobs.DueScanner]: one read across companies under platform scope
// (ADR 0006), the pending reminders whose due notice is not yet raised. It only lists; the due worker raises each
// notice in its own company transaction (TxScopeTenant, through the reminder repository) under the reminder's row lock.
type ReminderDueScannerPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReminderDueScannerPG wires the scanner.
func NewReminderDueScannerPG(pool *pgxpool.Pool, tx *pg.Transactor) *ReminderDueScannerPG {
	return &ReminderDueScannerPG{tx: tx, q: db.New(pool)}
}

var _ jobs.DueScanner = (*ReminderDueScannerPG)(nil)

// DueReminders lists up to limit candidates due at or before cutoff, the earliest first.
func (s *ReminderDueScannerPG) DueReminders(ctx context.Context, cutoff time.Time, limit int) ([]jobs.DueCandidate, error) {
	var out []jobs.DueCandidate
	err := s.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := s.q.WithTx(tx).ListRemindersDueToNotifyAllTenants(ctx, db.ListRemindersDueToNotifyAllTenantsParams{
			Cutoff:   pgconv.PgRequiredTimestamp(cutoff),
			RowLimit: int32(limit), //nolint:gosec // limit is the worker's constant, 500
		})
		if err != nil {
			return fmt.Errorf("crm reminder due scanner: query: %w", err)
		}
		out = make([]jobs.DueCandidate, 0, len(rows))
		for _, row := range rows {
			out = append(out, jobs.DueCandidate{
				TenantID:   tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
				ReminderID: reminder.ID(pgconv.UUIDFromPg(row.ID).String()),
			})
		}
		return nil
	})
	return out, err
}
