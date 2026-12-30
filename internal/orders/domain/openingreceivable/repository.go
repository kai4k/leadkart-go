package openingreceivable

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrNotFound — no opening receivable for the (tenant, id) pair (404).
var ErrNotFound = errors.New("openingreceivable: not found")

// ErrDuplicate — an entry with the same [Key] is already posted (a unique violation met on the write:
// another commit posted it after the import judged its rows).
var ErrDuplicate = errors.New("openingreceivable: an entry with this natural key is already posted")

// ErrSourceKeyTaken — an entry with the same source key is already posted (a unique violation met on
// the write: another commit landed the row after the import judged it).
var ErrSourceKeyTaken = errors.New("openingreceivable: an entry with this source key is already posted")

// Key is an entry's natural key, the way the old books name it (final review I1): a bill, or an on-account
// receipt, is its customer, kind, number and date (numbers repeat across financial years); a customer has
// one difference, so a difference's key is its customer alone ([Key.Unique]: a bill or an on-account
// receipt without a number has none). Build it with [KeyOf].
type Key struct {
	CustomerLeadID string
	Kind           Kind
	Number         string
	// BillDate is a calendar date at midnight UTC; zero for a difference.
	BillDate time.Time
}

// KeyOf is the natural key of an entry of kind for customerLeadID: the number trimmed and the date a
// calendar date, both dropped for a difference.
func KeyOf(customerLeadID string, kind Kind, number string, billDate time.Time) Key {
	if kind == KindDifference {
		return Key{CustomerLeadID: customerLeadID, Kind: kind}
	}
	return Key{CustomerLeadID: customerLeadID, Kind: kind, Number: strings.TrimSpace(number), BillDate: fieldcheck.CalendarDate(billDate)}
}

// Unique reports whether the key names one entry: a bill or an on-account receipt without a number has no
// natural key (two such entries of one customer on one date may both stand: MARG bills of invoice type I
// have no number, owner 2026-12-14), so only its source key protects it.
func (k Key) Unique() bool { return k.Kind == KindDifference || k.Number != "" }

// Key is the entry's natural key.
func (o *OpeningReceivable) Key() Key { return KeyOf(o.customerLeadID, o.kind, o.number, o.billDate) }

// Repository persists [OpeningReceivable] entries. An entry is posted once and never deleted; it takes two
// changes, which the database holds to (migration 20261231901004): the fill of a bill's missing number
// ([OpeningReceivable.FillNumber], owner 2026-12-14) and a cancel ([OpeningReceivable.Cancel]), after which the
// entry is history and its keys are free.
type Repository interface {
	// AddMany posts the entries in one multi-row insert (ADR 0080: unnest, never COPY) and writes each
	// one's receivable in the same transaction. Every entry belongs to tenantID. It joins the
	// transaction on ctx when there is one. An entry whose [Key] is already posted is [ErrDuplicate], one
	// whose source key is, [ErrSourceKeyTaken]; either posts none.
	AddMany(ctx context.Context, tenantID tenancy.ID, rs []*OpeningReceivable) error

	// GetByID returns the entry or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*OpeningReceivable, error)

	// UpdateByID runs mutator on the entry, locked, and stores it (its cancel, or else its filled number)
	// when the mutator asks to, with its receivable, in one transaction (TDL UpdateFn). No entry is
	// [ErrNotFound]; a filled number another entry of the key holds is [ErrDuplicate], and nothing changes.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, mutator func(*OpeningReceivable) (bool, error)) error

	// GetMovedPaise is what credit applications and credit notes have moved on the entry, net of reversals. Read
	// it under the customer's money lock.
	GetMovedPaise(ctx context.Context, tenantID tenancy.ID, id ID) (int64, error)

	// ListIDsByKey answers the tenant's entries holding one of keys, by key (a key no entry holds is
	// absent). It joins the transaction on ctx when there is one.
	ListIDsByKey(ctx context.Context, tenantID tenancy.ID, keys []Key) (map[Key]ID, error)

	// ListIDsBySourceKeys answers the entries an import landed under one of keys: each key's entry
	// and the import that landed it (a key no entry holds is absent). It joins the transaction on
	// ctx when there is one.
	ListIDsBySourceKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string]bulkimport.Known, error)
}
