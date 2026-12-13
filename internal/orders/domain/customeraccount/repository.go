package customeraccount

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrSourceKeyTaken is a source key another account already carries (the unique index on
// (tenant, source_key), met on the write: another commit landed the key after the import judged its
// rows). The import maps it to [bulkimport.ErrConflict].
var ErrSourceKeyTaken = errors.New("customer account: the source key is already on an account")

// ErrAccountExists is a customer that has an account already, met on the write: another commit set
// the account after the import judged its rows (the table's primary key). The import maps it to
// [bulkimport.ErrConflict]; a customer that already had an account when the chunk was judged is a
// clash of its row instead.
var ErrAccountExists = errors.New("customer account: the customer already has an account")

// Repository persists accounts. It owns the transaction unless the caller's unit of work is open on ctx.
type Repository interface {
	// GetByID returns the stored account, or a [NewAccount] when none is stored.
	GetByID(ctx context.Context, tenantID tenant.ID, leadID string) (*Account, error)
	// UpdateByID loads the account under a lock (a [NewAccount] when none is stored), runs fn and
	// persists with its history when fn answers (true, nil). expectedVersion must be the stored version
	// ([ErrVersionConflict] otherwise); a negative value skips the check.
	UpdateByID(ctx context.Context, tenantID tenant.ID, leadID string, expectedVersion int64, fn func(*Account) (bool, error)) error
	// AddMany stores the accounts a workbook import chunk created ([NewImported], every one of tenantID,
	// each for a new customer lead), with their history change, in one statement per table, joining the
	// transaction on ctx (the chunk's).
	// A source key another account carries is [ErrSourceKeyTaken], a customer that has an account
	// [ErrAccountExists].
	AddMany(ctx context.Context, tenantID tenant.ID, accounts []*Account) error
	// ListIDsBySourceKeys answers, among keys, the accounts that carry one as their source key: the key, the
	// account's customer lead id (its record id) and the import that landed it. A key no account carries
	// is absent. One statement, joining the transaction on ctx when there is one.
	ListIDsBySourceKeys(ctx context.Context, tenantID tenant.ID, keys []string) (map[string]bulkimport.Known, error)
	// ListTermsDays answers, among leadIDs, the customers whose account sets its own credit terms, with
	// those terms (a customer missing from the answer is on the company default). One statement, joining
	// the transaction on ctx.
	ListTermsDays(ctx context.Context, tenantID tenant.ID, leadIDs []string) (map[string]int, error)
	// ListLeadIDsWithAccount answers, among leadIDs, the customers that have an account stored, however
	// it came about. One statement, joining the transaction on ctx.
	ListLeadIDsWithAccount(ctx context.Context, tenantID tenant.ID, leadIDs []string) (map[string]bool, error)
}
