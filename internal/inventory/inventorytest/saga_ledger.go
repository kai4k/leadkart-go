package inventorytest

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MovementTotal is how many ledger rows of one type a source wrote, and their summed quantity.
type MovementTotal struct {
	Type      string
	Rows, Sum int64
}

// MovementTotals groups a source's ledger rows by type, ordered by type.
func MovementTotals(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, source string) ([]MovementTotal, error) {
	rows, err := MovementsBySource(ctx, tx, tenantID, source)
	if err != nil {
		return nil, err
	}
	by := map[string]*MovementTotal{}
	for _, m := range rows {
		t := by[m.Type]
		if t == nil {
			t = &MovementTotal{Type: m.Type}
			by[m.Type] = t
		}
		t.Rows++
		t.Sum += m.Quantity
	}
	out := make([]MovementTotal, 0, len(by))
	for _, t := range by {
		out = append(out, *t)
	}
	slices.SortFunc(out, func(a, b MovementTotal) int { return strings.Compare(a.Type, b.Type) })
	return out, nil
}

// MovementsOfTypes is the count and summed quantity of a source's rows of the given types, and the
// distinct members they are booked to (sorted).
func MovementsOfTypes(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, source string, types ...string) (rows, sum int64, actors []string, err error) {
	all, err := MovementsBySource(ctx, tx, tenantID, source)
	if err != nil {
		return 0, 0, nil, err
	}
	for _, m := range all {
		if !slices.Contains(types, m.Type) {
			continue
		}
		rows++
		sum += m.Quantity
		if m.ActorMembershipID.Valid {
			actors = append(actors, pgconv.UUIDFromPg(m.ActorMembershipID).String())
		}
	}
	slices.Sort(actors)
	return rows, sum, slices.Compact(actors), nil
}
