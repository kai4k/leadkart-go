package calllog

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound is returned by Repository.GetByID when no call log exists
// for the supplied identifier.
var ErrNotFound = errs.New(errs.KindNotFound, "call_log", "call log not found")

// ErrSourceKeyTaken is a call whose import key the company holds already (two commits racing for one row).
var ErrSourceKeyTaken = errs.New(errs.KindConflict, "call_log", "a call with this source key exists")

// Keyed is a call named by its source key: its id and the import that landed it.
type Keyed struct {
	ID       ID
	ImportID uuid.UUID
}

// Repository persists CallLog aggregates. Append-only — no UpdateByID;
// the Slice-1 surface is intentionally minimal.
//
// Tenant scoping (ADR 0062 — TDL canon): every method that takes an ID
// without an aggregate ALSO takes an EXPLICIT tenantID parameter. The
// adapter binds the GUC from the parameter at tx-begin (NOT from ctx-
// tenancy.WithID — that's a domain value in context, which Khorikov §11
// + Cheney mark as a hidden input).
//
// arch-test:append-only table=crm.call_logs — a call is logged once (ADR 0060).
type Repository interface {
	// Add persists a brand-new CallLog from [New] and drains its
	// events into the crm.outbox in the same transaction. The aggregate
	// already carries its TenantID — no separate param needed.
	Add(ctx context.Context, c *CallLog) error

	// GetByID returns the call log from the supplied tenant or
	// [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*CallLog, error)

	// AddMany persists the calls of ONE lead follow-ups import chunk (all of tenantID and of one import), in one
	// statement, joining the surrounding transaction. A source key the company already holds is
	// [ErrSourceKeyTaken]. An imported call records no event.
	AddMany(ctx context.Context, tenantID tenant.ID, calls []*CallLog) error

	// ListIDsBySourceKeys is, for the keys among keys that a call of tenantID carries as the key an import landed it
	// under, its id and the import that landed it.
	ListIDsBySourceKeys(ctx context.Context, tenantID tenant.ID, keys []string) (map[string]Keyed, error)

	// ListPageByLead is one keyset page (ADR 0038) of a lead's call log, newest first on
	// (logged_at, id): the SQL does the paging, so a long-lived customer's log never loads whole.
	ListPageByLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*CallLog], error)
}
