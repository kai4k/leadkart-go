// Package bulktransfer is the one pattern behind every "move a leaver's records to someone else"
// call (ADR 0076 L6, W5): CRM leads and Tasks work items both take either a list of ids or
// "everything this member holds", bounded to one page of work per call, and report what moved,
// what was skipped and how much is left. The selection rule, the bound and the paging loop live
// here; each module keeps only what is its own (the per-record move, the wire codes).
package bulktransfer

import (
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// Max is the most records one bulk call moves: one transaction, bounded.
const Max = 500

// ErrSelection surfaces when a call names neither record ids nor a source member, both, or more
// ids than [Max].
var ErrSelection = errors.New("bulk transfer: name either record ids or a source member")

// Limit is the bound of one call: n when it is within 1..Max, otherwise Max.
func Limit(n int) int {
	if n <= 0 || n > Max {
		return Max
	}
	return n
}

// CheckSelection enforces "exactly one of": named is how many record ids the caller listed, from
// the source member they named ("" when none).
func CheckSelection(named int, from string) error {
	if (named == 0) == (from == "") {
		return ErrSelection
	}
	return nil
}

// Pick chooses the records of one call. With named ids it returns them deduplicated, or
// [ErrSelection] when there are more than limit. Without, it pages through list (the source
// member's records, newest page first as the module orders them) and keeps what keep accepts: the
// first limit of them, and how many more qualify (counting stops once a whole page of them is
// known to remain, so remaining is at most [Max]; callers repeat while it is above zero).
func Pick[ID comparable, Item any](
	named []ID,
	limit int,
	bind pagination.Binding,
	list func(cursor pagination.Cursor) (pagination.Page[Item], error),
	keep func(Item) (ID, bool),
) (ids []ID, remaining int, err error) {
	limit = Limit(limit)
	if len(named) > 0 {
		seen := make(map[ID]struct{}, len(named))
		for _, id := range named {
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				ids = append(ids, id)
			}
		}
		if len(ids) > limit {
			return nil, 0, fmt.Errorf("bulk transfer: %d records named, at most %d: %w", len(ids), limit, ErrSelection)
		}
		return ids, 0, nil
	}
	var cursor pagination.Cursor
	for {
		page, err := list(cursor)
		if err != nil {
			return nil, 0, fmt.Errorf("bulk transfer: list the source member's records: %w", err)
		}
		for _, item := range page.Items {
			id, ok := keep(item)
			if !ok {
				continue
			}
			if len(ids) < limit {
				ids = append(ids, id)
			} else {
				remaining++
			}
		}
		if !page.HasMore || remaining >= Max {
			return ids, remaining, nil
		}
		if cursor, err = pagination.Decode(page.NextCursor, bind); err != nil {
			return nil, 0, fmt.Errorf("bulk transfer: next page: %w", err)
		}
	}
}
