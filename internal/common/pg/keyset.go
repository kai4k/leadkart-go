package pg

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// KeysetPage is the one skeleton of a tenant-scoped keyset read (ADR 0038): clamp the page size,
// run read inside a tenant transaction with LIMIT page_size + 1 (peek one extra), map each row to
// its item and build the page. read receives that limit; cursorOf names the (sort value, id) of an
// item; list is the list's key ([pagination.BindTenant]: its cursor opens for this tenant and this list only). The transaction joins the caller's when ctx carries one (see [Transactor.JoinTxPgxTenant]),
// so a history read inside a unit of work never takes a second connection.
func KeysetPage[Row, Item any]( // arch-test:bare-any-generic — pure container plumbing; neither type needs a constraint.
	ctx context.Context,
	t *Transactor,
	tenantID tenancy.ID,
	pageSize int,
	list string,
	read func(ctx context.Context, tx pgx.Tx, limit int32) ([]Row, error),
	toItem func(Row) Item,
	cursorOf func(Item) pagination.Cursor,
) (pagination.Page[Item], error) {
	clamped := pagination.ClampPageSize(pageSize)
	var rows []Row
	err := t.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		got, err := read(ctx, tx, int32(clamped)+1) //nolint:gosec // clamped ≤ 200 by ClampPageSize
		if err != nil {
			return err
		}
		rows = got
		return nil
	})
	if err != nil {
		return pagination.Page[Item]{}, fmt.Errorf("keyset page: %w", err)
	}
	items := make([]Item, 0, len(rows))
	for _, row := range rows {
		items = append(items, toItem(row))
	}
	return pagination.BuildPage(items, clamped, pagination.BindTenant(list, tenantID), cursorOf)
}
