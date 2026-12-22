package crmtest

import (
	"context"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// PendingRemindersOfType is how many pending reminders of the type the member holds, through the shipped
// ListPendingRemindersPage inside the caller's tenant-scoped transaction (a page of at most 1000).
func PendingRemindersOfType(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, assigneeID, typ string) (int, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return 0, err
	}
	aid, err := pgconv.ParseUUID("assignee id", assigneeID)
	if err != nil {
		return 0, err
	}
	rows, err := db.New(tx).ListPendingRemindersPage(ctx, db.ListPendingRemindersPageParams{TenantID: tid, Assignee: aid, Type: &typ, PageSize: 1000})
	if err != nil {
		return 0, fmt.Errorf("list pending reminders: %w", err)
	}
	return len(rows), nil
}
