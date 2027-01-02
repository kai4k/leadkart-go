package openingpayable

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrNotFound — no opening payable for the (tenant, id) pair (404).
var ErrNotFound = errors.New("openingpayable: not found")

// ErrDuplicate — an entry with the same [Key] is already posted (a unique violation met on the write:
// another commit posted it after the import judged its rows).
var ErrDuplicate = errors.New("openingpayable: an entry with this natural key is already posted")

// ErrSourceKeyTaken — an entry already carries the source key (a unique violation met on the write: another
// commit landed the same row after the import judged it).
var ErrSourceKeyTaken = errors.New("openingpayable: an entry with this source key is already posted")

// Key is an entry's natural key, the way the old books name it (final review I1): a bill, or an on-account
// payment, is its supplier, kind, number and date (numbers repeat across financial years); a supplier has
// one difference, so a difference's key is its supplier alone ([Key.Unique]: a bill or an on-account
// payment without a number has none). Build it with [KeyOf].
type Key struct {
	SupplierID string
	Kind       Kind
	Number     string
	// BillDate is a calendar date at midnight UTC; zero for a difference.
	BillDate time.Time
}

// KeyOf is the natural key of an entry of kind for supplierID: the number trimmed and the date a
// calendar date, both dropped for a difference.
func KeyOf(supplierID string, kind Kind, number string, billDate time.Time) Key {
	if kind == KindDifference {
		return Key{SupplierID: supplierID, Kind: kind}
	}
	return Key{SupplierID: supplierID, Kind: kind, Number: strings.TrimSpace(number), BillDate: fieldcheck.CalendarDate(billDate)}
}

// Unique reports whether the key names one entry: a bill or an on-account payment without a number has no
// natural key (two such entries of one supplier on one date may both stand: MARG bills of invoice type I
// have no number, owner 2026-12-14), so only its source key protects it.
func (k Key) Unique() bool { return k.Kind == KindDifference || k.Number != "" }

// Key is the entry's natural key.
func (o *OpeningPayable) Key() Key { return KeyOf(o.supplierID, o.kind, o.number, o.billDate) }

// Repository persists [OpeningPayable] entries. An entry is never deleted; its imported values are
// written once, and only its settlement moves ([OpeningPayable.ApplyPayment]).
type Repository interface {
	// AddMany posts the entries in one multi-row insert (ADR 0080: unnest, never COPY). Every entry
	// belongs to tenantID. It joins the transaction on ctx when there is one. An entry whose [Key] is
	// already posted is [ErrDuplicate], a source key already carried [ErrSourceKeyTaken]; either posts none. The
	// entries' Registered events drain as one batched integration event in the same transaction.
	AddMany(ctx context.Context, tenantID tenancy.ID, ps []*OpeningPayable) error

	// ListIDsBySourceKeys answers the tenant's entries carrying one of keys, by key (a key no entry carries is
	// absent): the record is its own claim. It joins the transaction on ctx when there is one.
	ListIDsBySourceKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string]Keyed, error)

	// GetByID returns the entry or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*OpeningPayable, error)

	// ListIDsByKey answers the tenant's entries holding one of keys, by key (a key no entry holds is
	// absent). It joins the transaction on ctx when there is one.
	ListIDsByKey(ctx context.Context, tenantID tenancy.ID, keys []Key) (map[Key]ID, error)

	// ListBillKeys answers the keys of the suppliers' live, numbered opening bills: the invoices the books took
	// over, which are not entered again as a purchase bill. It joins the transaction on ctx when there is one.
	ListBillKeys(ctx context.Context, tenantID tenancy.ID, supplierIDs []string) ([]Key, error)

	// UpdateByID row-locks the entry, runs mutator and persists its settlement when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, mutator func(*OpeningPayable) (bool, error)) error
}

// Keyed is a record named by its source key: its id and the import that landed it (what ADR 0081 rule 2
// tells a repeat inside one workbook from a key an earlier import landed by).
type Keyed struct {
	ID       ID
	ImportID uuid.UUID
}
