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
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadDirectory is the pgx/sqlc-backed lead-contact directory (the ContactReader and LeadDirectory
// ports of Dispatch, the Home and Orders): the contact of a page of leads in one read, and a name
// search answering with ids, for the modules that hold only a lead id (Orders).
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

// Contacts satisfies the consumers' lead-contact ports.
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
			out[pgconv.UUIDFromPg(r.ID).String()] = leadcontact.Contact{Name: r.ContactName, City: r.City, PhoneE164: deref(r.PhoneE164)}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SearchByName satisfies the consumers' lead-contact ports.
func (d *LeadDirectory) SearchByName(ctx context.Context, tenantID tenancy.ID, query string, limit int) ([]string, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("crm lead directory: parse tenant id %q: %w", tenantID, err)
	}
	out := []string{}
	prefix := strings.TrimSpace(query)
	if prefix == "" {
		return out, nil // an empty prefix would range over every lead
	}
	err = d.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := d.q.WithTx(tx).SearchLeadIDsByName(ctx, db.SearchLeadIDsByNameParams{
			TenantID: pgconv.PgUUID(tid), NamePrefix: prefix, RowLimit: int32(limit), //nolint:gosec // the caller's cap, a few thousand at most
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

// SearchByNameAssignedTo satisfies the consumers' lead-contact ports: the same range, inside the scope's members.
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
	prefix := strings.TrimSpace(query)
	if len(members) == 0 || prefix == "" {
		return out, nil
	}
	err = d.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := d.q.WithTx(tx).SearchLeadIDsByNameAssignedTo(ctx, db.SearchLeadIDsByNameAssignedToParams{
			TenantID: pgconv.PgUUID(tid), Assignees: members, NamePrefix: prefix, RowLimit: int32(limit), //nolint:gosec // the caller's cap, a few thousand at most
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

var _ query.LeadAddressReader = (*LeadDirectory)(nil)

// LeadAddressFacts satisfies [query.LeadAddressReader]: one primary-key read, joining the transaction
// in ctx (the dispatch's) when there is one.
func (d *LeadDirectory) LeadAddressFacts(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) (query.LeadAddressFacts, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return query.LeadAddressFacts{}, fmt.Errorf("crm lead directory: parse tenant id %q: %w", tenantID, err)
	}
	lid, err := uuid.Parse(leadID.String())
	if err != nil {
		return query.LeadAddressFacts{}, fmt.Errorf("crm lead directory: parse lead id %q: %w", leadID, err)
	}
	var out query.LeadAddressFacts
	err = d.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := d.q.WithTx(tx).GetLeadAddressFacts(ctx, db.GetLeadAddressFactsParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(lid)})
		if qerr != nil {
			return fmt.Errorf("crm lead directory: address facts: %w", qerr)
		}
		if len(rows) == 0 {
			return query.ErrLeadNotFound
		}
		out = query.LeadAddressFacts{Name: rows[0].ContactName, HasAddress: rows[0].HasAddress, HasPincode: rows[0].HasPincode}
		return nil
	})
	return out, err
}
