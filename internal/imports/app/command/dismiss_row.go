package command

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// DismissRow closes one open row of the company's Import inbox for good, with the caller's reason, at
// the version the caller read. May reports whether the caller may import a kind: a row of any other
// kind is not theirs (not found).
type DismissRow struct {
	TenantID tenant.ID
	Actor    bulkimport.Actor
	May      func(bulkimport.Kind) bool
	RowID    inbox.ID
	Version  int64
	Reason   string
}

// DismissRowHandler dismisses an inbox row and, in the same tenant transaction, tells each of its open
// children (the rows waiting for its kind and key) that their parent was dismissed: they stay open,
// with the reason parent_dismissed. Nothing is deleted: the row keeps its payload, reasons and the
// dismissal's reason and author.
type DismissRowHandler struct {
	uow  pg.TenantUnitOfWork
	rows inbox.Repository
	now  func() time.Time
}

// NewDismissRowHandler wires the handler.
func NewDismissRowHandler(uow pg.TenantUnitOfWork, rows inbox.Repository, now func() time.Time) DismissRowHandler {
	if uow == nil || rows == nil || now == nil {
		panic("imports command: NewDismissRowHandler uow, inbox and now required")
	}
	return DismissRowHandler{uow: uow, rows: rows, now: now}
}

// Handle dismisses the row. Errors: inbox.ErrNotFound, inbox.ErrClosed, inbox.ErrVersionConflict, and
// inbox.ErrInvalid wrapping a *humantext.Error for a reason that is blank, too long or holds a refused
// character.
func (h DismissRowHandler) Handle(ctx context.Context, cmd DismissRow) error {
	return h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		now := h.now()
		by := logActor(cmd.Actor.MembershipID, cmd.Actor.OperatorPersonID)
		var parent inbox.Ref
		err := h.rows.UpdateByID(ctx, cmd.TenantID, cmd.RowID, func(r *inbox.Row) (bool, error) {
			if err := mayChange(r, cmd.May, cmd.Version); err != nil {
				return false, err
			}
			parent = inbox.Ref{Kind: r.Kind(), SourceKey: r.SourceKey()}
			return true, r.Dismiss(cmd.Reason, by, now)
		})
		if err != nil {
			return fmt.Errorf("dismiss inbox row: %w", err)
		}
		if parent.SourceKey == "" {
			return nil // a row held without a key is no row's parent
		}
		return h.tellChildren(ctx, cmd.TenantID, parent, now)
	})
}

// tellChildren turns every open row waiting for parent to parent_dismissed, one statement per
// bulkimport.MaxRows rows. Children of every kind are told, the caller's import permissions aside: the
// parent they wait for is gone whoever may land them (a retry, by contrast, lands only the kinds the
// caller may import).
func (h DismissRowHandler) tellChildren(ctx context.Context, tenantID tenant.ID, parent inbox.Ref, now time.Time) error {
	children, err := h.rows.ListOpenWaitingOn(ctx, tenantID, parent.Kind, []string{parent.SourceKey})
	if err != nil {
		return fmt.Errorf("dismiss inbox row: children: %w", err)
	}
	ids := make([]inbox.ID, len(children))
	for i, c := range children {
		ids[i] = c.ID()
	}
	for chunk := range slices.Chunk(ids, bulkimport.MaxRows) {
		err := h.rows.UpdateByIDs(ctx, tenantID, chunk, func(r *inbox.Row) (bool, error) {
			if r.Status() != inbox.StatusOpen {
				return false, nil
			}
			return true, r.ParentDismissed(now)
		})
		if err != nil {
			return fmt.Errorf("dismiss inbox row: children: %w", err)
		}
	}
	return nil
}
