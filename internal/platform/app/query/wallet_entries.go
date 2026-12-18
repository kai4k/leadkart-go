package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// SortAt is the sort key of the allowance statement (its OpenAPI enum values are "at:desc" and "at:asc").
const SortAt = "at"

// WalletEntryLead is the lead of an entry as the company that still owns it may see it: the name masked, and the city.
type WalletEntryLead struct {
	ID         string
	MaskedName string
	City       string
}

// WalletEntry is one line of the allowance statement: a free use of the allowance or a charge. A declined request moved
// nothing and is not a line. Lead is nil when the company no longer owns the lead.
type WalletEntry struct {
	ID                 string
	Kind               string
	PurchaseID         string
	Lead               *WalletEntryLead
	AmountPaisa        int64
	ListPricePaisa     int64
	BalanceAfterPaisa  int64
	AllowanceUsedAfter int
	At                 time.Time
}

// WalletEntryFilter narrows the statement; the zero value is no filter. From and To are instants, [From, To).
type WalletEntryFilter struct {
	Kinds    []string
	From, To *time.Time
}

// WalletEntryReader is the read side of the statement, declared with its consumer.
type WalletEntryReader interface {
	ListWalletEntries(ctx context.Context, tenant leadaccount.TenantID, sort listquery.Sort, f WalletEntryFilter, cursor pagination.Cursor, limit int) ([]WalletEntry, error)
}

// ListWalletEntriesQuery is one page request of one company's statement.
type ListWalletEntriesQuery struct {
	TenantID leadaccount.TenantID
	Sort     listquery.Sort
	Filter   WalletEntryFilter
	Cursor   pagination.Cursor
	PageSize int
}

// ListWalletEntriesHandler pages a company's allowance statement.
type ListWalletEntriesHandler struct{ reader WalletEntryReader }

// NewListWalletEntriesHandler wires the handler.
func NewListWalletEntriesHandler(reader WalletEntryReader) ListWalletEntriesHandler {
	return ListWalletEntriesHandler{reader: reader}
}

// Handle answers one page; the cursor of its last row stands on its time.
func (h ListWalletEntriesHandler) Handle(ctx context.Context, q ListWalletEntriesQuery) (pagination.Page[WalletEntry], error) {
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.reader.ListWalletEntries(ctx, q.TenantID, q.Sort, q.Filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[WalletEntry]{}, fmt.Errorf("list wallet entries: %w", err)
	}
	return pagination.BuildPage(rows, size, func(e WalletEntry) pagination.Cursor {
		return pagination.Cursor{Key: q.Sort.String(), SortValue: e.At, ID: e.ID, Bind: WalletEntriesCursorBind(q.TenantID)}
	})
}

// The two directions of the statement.
var (
	WalletEntrySortNewest = listquery.Sort{Key: SortAt, Dir: listquery.Desc}
	WalletEntrySortOldest = listquery.Sort{Key: SortAt, Dir: listquery.Asc}
)

// WalletEntriesCursorBind is what the allowance statement's cursors are bound to besides the sort: the list and the company, so a cursor of another
// list or company is refused (invalid_cursor).
func WalletEntriesCursorBind(tenant leadaccount.TenantID) string {
	return "platform.lead_wallet_entries|" + tenant.String()
}
