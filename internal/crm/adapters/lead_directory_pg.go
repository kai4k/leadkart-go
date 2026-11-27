package adapters

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// LeadDirectory is the pgx/sqlc-backed [leadcontact.Directory]: the contact of a page of leads in one
// read, and a name search answering with ids, for the modules that hold only a lead id (Orders).
// Tenant-scoped twice, like every CRM read: the statement filters tenant_id and the transaction binds
// the tenant GUC so RLS holds.
type LeadDirectory struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewLeadDirectory wires the directory.
func NewLeadDirectory(pool *pgxpool.Pool, tx *pg.Transactor) *LeadDirectory {
	return &LeadDirectory{tx: tx, q: db.New(pool)}
}

var _ leadcontact.Directory = (*LeadDirectory)(nil)

// Contacts satisfies [leadcontact.Directory].
func (d *LeadDirectory) Contacts(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]leadcontact.Contact, error) {
	out := make(map[string]leadcontact.Contact, len(leadIDs))
	if len(leadIDs) == 0 {
		return out, nil
	}
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("crm lead directory: parse tenant id %q: %w", tenantID, err)
	}
	ids := make([]pgtype.UUID, 0, len(leadIDs))
	for _, s := range leadIDs {
		id, perr := uuid.Parse(s)
		if perr != nil {
			return nil, fmt.Errorf("crm lead directory: parse lead id %q: %w", s, perr)
		}
		ids = append(ids, pgconv.PgUUID(id))
	}
	err = d.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := d.q.WithTx(tx).ListLeadContactsByIDs(ctx, db.ListLeadContactsByIDsParams{TenantID: pgconv.PgUUID(tid), LeadIds: ids})
		if qerr != nil {
			return fmt.Errorf("crm lead directory: contacts: %w", qerr)
		}
		for _, r := range rows {
			out[pgconv.UUIDFromPg(r.ID).String()] = leadcontact.Contact{Name: r.ContactName, PhoneE164: r.PhoneE164}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SearchByName satisfies [leadcontact.Directory].
func (d *LeadDirectory) SearchByName(ctx context.Context, tenantID tenancy.ID, query string, limit int) ([]string, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("crm lead directory: parse tenant id %q: %w", tenantID, err)
	}
	out := []string{}
	err = d.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		from, to := nameKeyRange(query)
		rows, qerr := d.q.WithTx(tx).SearchLeadIDsByName(ctx, db.SearchLeadIDsByNameParams{
			TenantID: pgconv.PgUUID(tid), KeyFrom: from, KeyTo: to, RowLimit: int32(limit), //nolint:gosec // the caller's cap, a few thousand at most
		})
		if qerr != nil {
			return fmt.Errorf("crm lead directory: search: %w", qerr)
		}
		for _, id := range rows {
			out = append(out, pgconv.UUIDFromPg(id).String())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SearchByNameAssignedTo satisfies [leadcontact.Directory]: the same range, inside the scope's members.
func (d *LeadDirectory) SearchByNameAssignedTo(ctx context.Context, tenantID tenancy.ID, query string, assignees []string, limit int) ([]string, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("crm lead directory: parse tenant id %q: %w", tenantID, err)
	}
	members := make([]pgtype.UUID, 0, len(assignees)) // never nil: NULL would make "= ANY" match nothing by accident
	for _, s := range assignees {
		id, perr := uuid.Parse(s)
		if perr != nil {
			return nil, fmt.Errorf("crm lead directory: parse assignee id %q: %w", s, perr)
		}
		members = append(members, pgconv.PgUUID(id))
	}
	out := []string{}
	if len(members) == 0 {
		return out, nil
	}
	err = d.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		from, to := nameKeyRange(query)
		rows, qerr := d.q.WithTx(tx).SearchLeadIDsByNameAssignedTo(ctx, db.SearchLeadIDsByNameAssignedToParams{
			TenantID: pgconv.PgUUID(tid), Assignees: members, KeyFrom: from, KeyTo: to, RowLimit: int32(limit), //nolint:gosec // the caller's cap, a few thousand at most
		})
		if qerr != nil {
			return fmt.Errorf("crm lead directory: scoped search: %w", qerr)
		}
		for _, id := range rows {
			out = append(out, pgconv.UUIDFromPg(id).String())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// nameKeyRange is the half-open range [from, to) of lower-cased names that start with query: the
// lower-cased text, and the same text with its last character raised by one. Plain characters, so a
// person typing "50%" or "a_b" searches for exactly those (there are no wildcards in a range).
func nameKeyRange(query string) (from, to string) {
	from = strings.ToLower(strings.TrimSpace(query))
	runes := []rune(from)
	if len(runes) == 0 {
		return from, from
	}
	runes[len(runes)-1]++
	return from, string(runes)
}
