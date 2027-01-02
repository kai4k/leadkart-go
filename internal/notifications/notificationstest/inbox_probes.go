// Package notificationstest holds Notifications probes for tests in other packages.
//
// Every function goes through a shipped [db.Queries] method inside the tenant-scoped
// transaction the caller holds, so a test never writes SQL.
package notificationstest

import (
	"context"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/notifications/adapters/db"
)

// CountOfCategory is how many notifications of the category the recipient has, in any state: the inbox history
// (ListNotificationsForRecipientPage) read from after the newest row, at most a page.
func CountOfCategory(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID, recipientID, category string) (int, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return 0, err
	}
	rid, err := pgconv.ParseUUID("recipient id", recipientID)
	if err != nil {
		return 0, err
	}
	rows, err := db.New(tx).ListNotificationsForRecipientPage(ctx, db.ListNotificationsForRecipientPageParams{
		TenantID: tid, RecipientMembershipID: rid, CategoryFilter: []string{category},
		CursorCreatedAt: pgconv.PgTimestampAfterAll(),
		CursorID:        pgtype.UUID{Bytes: [16]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, Valid: true},
		Limit:           100,
	})
	if err != nil {
		return 0, fmt.Errorf("list notifications: %w", err)
	}
	return len(rows), nil
}
