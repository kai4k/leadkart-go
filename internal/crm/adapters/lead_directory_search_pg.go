package adapters

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// leadIDSearch runs one id-only lead search statement in the tenant's transaction.
type leadIDSearch func(ctx context.Context, q *db.Queries, tenantID pgtype.UUID) ([]pgtype.UUID, error)

// searchIDs runs run under the tenant's GUC and answers the ids it found, as strings, never nil.
func (d *LeadDirectory) searchIDs(ctx context.Context, tenantID tenancy.ID, what string, run leadIDSearch) ([]string, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("crm lead directory: parse tenant id %q: %w", tenantID, err)
	}
	out := []string{}
	err = d.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		ids, qerr := run(ctx, d.q.WithTx(tx), pgconv.PgUUID(tid))
		if qerr != nil {
			return fmt.Errorf("crm lead directory: %s search: %w", what, qerr)
		}
		for _, id := range ids {
			out = append(out, pgconv.UUIDFromPg(id).String())
		}
		return nil
	})
	return out, err
}

// memberUUIDs parses a scope's members; never nil (NULL would make `= ANY` match nothing by accident).
func memberUUIDs(assignees []string) ([]pgtype.UUID, error) {
	members := make([]pgtype.UUID, 0, len(assignees))
	for _, s := range assignees {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("crm lead directory: parse assignee id %q: %w", s, err)
		}
		members = append(members, pgconv.PgUUID(id))
	}
	return members, nil
}

// phoneDigits is the digits a phone search reads (4 to 10: a prefix, or the whole number); "" for a blank
// search, an error (a listquery refusal) for text that is not one.
func phoneDigits(query string) (string, error) {
	p, err := listquery.ParsePhone(query)
	return p.Digits, err
}

// SearchByPhone satisfies the consumers' lead-contact ports: the ids of the tenant's leads whose number starts
// with the digits of query (all ten are an exact match). A query that is not a phone search is the listquery
// refusal; a blank one finds nothing.
func (d *LeadDirectory) SearchByPhone(ctx context.Context, tenantID tenancy.ID, query string, limit int) ([]string, error) {
	digits, err := phoneDigits(query)
	if err != nil || digits == "" {
		return []string{}, err
	}
	return d.searchByDigits(ctx, tenantID, digits, limit)
}

// searchByDigits is the company-wide phone search over digits already read ([phoneDigits]).
func (d *LeadDirectory) searchByDigits(ctx context.Context, tenantID tenancy.ID, digits string, limit int) ([]string, error) {
	return d.searchIDs(ctx, tenantID, "phone", func(ctx context.Context, q *db.Queries, tid pgtype.UUID) ([]pgtype.UUID, error) {
		return q.SearchLeadIDsByPhone(ctx, db.SearchLeadIDsByPhoneParams{TenantID: tid, Digits: digits, RowLimit: int32(limit)}) //nolint:gosec // the caller's cap, a few thousand at most
	})
}

// SearchByPhoneAssignedTo is SearchByPhone inside a restricted lead scope: only the leads assigned to one of the members.
func (d *LeadDirectory) SearchByPhoneAssignedTo(ctx context.Context, tenantID tenancy.ID, query string, assignees []string, limit int) ([]string, error) {
	digits, err := phoneDigits(query)
	if err != nil || digits == "" {
		return []string{}, err
	}
	return d.searchByDigitsAssignedTo(ctx, tenantID, digits, assignees, limit)
}

// searchByDigitsAssignedTo is the scoped phone search over digits already read.
func (d *LeadDirectory) searchByDigitsAssignedTo(ctx context.Context, tenantID tenancy.ID, digits string, assignees []string, limit int) ([]string, error) {
	members, err := memberUUIDs(assignees)
	if err != nil || len(members) == 0 {
		return []string{}, err
	}
	return d.searchIDs(ctx, tenantID, "scoped phone", func(ctx context.Context, q *db.Queries, tid pgtype.UUID) ([]pgtype.UUID, error) {
		return q.SearchLeadIDsByPhoneAssignedTo(ctx, db.SearchLeadIDsByPhoneAssignedToParams{TenantID: tid, Assignees: members, Digits: digits, RowLimit: int32(limit)}) //nolint:gosec // as above
	})
}

// SearchByGSTIN satisfies the consumers' lead-contact ports: the ids of the tenant's leads with exactly this GSTIN
// (upper case). A blank one finds nothing.
func (d *LeadDirectory) SearchByGSTIN(ctx context.Context, tenantID tenancy.ID, gstin string, limit int) ([]string, error) {
	if gstin == "" {
		return []string{}, nil
	}
	return d.searchIDs(ctx, tenantID, "gstin", func(ctx context.Context, q *db.Queries, tid pgtype.UUID) ([]pgtype.UUID, error) {
		return q.SearchLeadIDsByGSTIN(ctx, db.SearchLeadIDsByGSTINParams{TenantID: tid, Gstin: gstin, RowLimit: int32(limit)}) //nolint:gosec // the caller's cap, a few thousand at most
	})
}

// SearchByGSTINAssignedTo is SearchByGSTIN inside a restricted lead scope.
func (d *LeadDirectory) SearchByGSTINAssignedTo(ctx context.Context, tenantID tenancy.ID, gstin string, assignees []string, limit int) ([]string, error) {
	members, err := memberUUIDs(assignees)
	if err != nil || len(members) == 0 || gstin == "" {
		return []string{}, err
	}
	return d.searchIDs(ctx, tenantID, "scoped gstin", func(ctx context.Context, q *db.Queries, tid pgtype.UUID) ([]pgtype.UUID, error) {
		return q.SearchLeadIDsByGSTINAssignedTo(ctx, db.SearchLeadIDsByGSTINAssignedToParams{TenantID: tid, Assignees: members, Gstin: gstin, RowLimit: int32(limit)}) //nolint:gosec // as above
	})
}

// poolEntry reports whether a lead scope names the unassigned pool, and the members without that entry.
func poolEntry(scope []string) (members []string, pool bool) {
	for _, s := range scope {
		if s == crmlead.UnassignedPool {
			pool = true
			continue
		}
		members = append(members, s)
	}
	return members, pool
}

var _ query.LeadSearcher = (*LeadDirectory)(nil)

// FindByName satisfies [query.LeadSearcher]: the company's leads whose name starts with the text (a nil scope), or
// those inside the lead scope: the members' leads and, when the scope names it, the unassigned pool. The cap
// counts only what the scope sees.
func (d *LeadDirectory) FindByName(ctx context.Context, tenantID tenancy.ID, text string, scope []string, limit int) ([]string, error) {
	if scope == nil {
		return d.SearchByName(ctx, tenantID, text, limit)
	}
	prefix := strings.TrimSpace(text)
	if prefix == "" {
		return []string{}, nil
	}
	members, pool := poolEntry(scope)
	out, err := d.SearchByNameAssignedTo(ctx, tenantID, prefix, members, limit)
	if err != nil || !pool {
		return out, err
	}
	pooled, err := d.searchIDs(ctx, tenantID, "pool name", func(ctx context.Context, q *db.Queries, tid pgtype.UUID) ([]pgtype.UUID, error) {
		return q.SearchLeadIDsByNameUnassigned(ctx, db.SearchLeadIDsByNameUnassignedParams{TenantID: tid, NamePrefix: prefix, RowLimit: int32(limit)}) //nolint:gosec // the caller's cap, a few thousand at most
	})
	return append(out, pooled...), err
}

// FindByPhone is [LeadDirectory.FindByName] for a phone prefix. digits are the digits a phone search already read
// (listquery.Phone.Digits: the port parsed the typed text once, so a number typed with a leading zero is not read twice).
func (d *LeadDirectory) FindByPhone(ctx context.Context, tenantID tenancy.ID, digits string, scope []string, limit int) ([]string, error) {
	if digits == "" {
		return []string{}, nil
	}
	if scope == nil {
		return d.searchByDigits(ctx, tenantID, digits, limit)
	}
	members, pool := poolEntry(scope)
	out, err := d.searchByDigitsAssignedTo(ctx, tenantID, digits, members, limit)
	if err != nil || !pool {
		return out, err
	}
	pooled, err := d.searchIDs(ctx, tenantID, "pool phone", func(ctx context.Context, q *db.Queries, tid pgtype.UUID) ([]pgtype.UUID, error) {
		return q.SearchLeadIDsByPhoneUnassigned(ctx, db.SearchLeadIDsByPhoneUnassignedParams{TenantID: tid, Digits: digits, RowLimit: int32(limit)}) //nolint:gosec // as above
	})
	return append(out, pooled...), err
}
