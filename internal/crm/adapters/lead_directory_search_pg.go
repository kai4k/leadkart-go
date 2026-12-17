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
	err = d.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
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
	members, err := memberUUIDs(assignees)
	if err != nil || len(members) == 0 {
		return []string{}, err
	}
	return d.searchIDs(ctx, tenantID, "scoped phone", func(ctx context.Context, q *db.Queries, tid pgtype.UUID) ([]pgtype.UUID, error) {
		return q.SearchLeadIDsByPhoneAssignedTo(ctx, db.SearchLeadIDsByPhoneAssignedToParams{TenantID: tid, Assignees: members, Digits: digits, RowLimit: int32(limit)}) //nolint:gosec // as above
	})
}

// SearchByGSTIN satisfies the consumers' lead-contact ports: the ids of the tenant's leads with exactly this
// GSTIN (case and surrounding spaces ignored); a blank query finds nothing.
func (d *LeadDirectory) SearchByGSTIN(ctx context.Context, tenantID tenancy.ID, query string, limit int) ([]string, error) {
	key := strings.ToUpper(strings.TrimSpace(query))
	if key == "" {
		return []string{}, nil
	}
	return d.searchIDs(ctx, tenantID, "gstin", func(ctx context.Context, q *db.Queries, tid pgtype.UUID) ([]pgtype.UUID, error) {
		return q.SearchLeadIDsByGSTIN(ctx, db.SearchLeadIDsByGSTINParams{TenantID: tid, Gstin: key, RowLimit: int32(limit)}) //nolint:gosec // as above
	})
}

// SearchByGSTINAssignedTo is SearchByGSTIN inside a restricted lead scope.
func (d *LeadDirectory) SearchByGSTINAssignedTo(ctx context.Context, tenantID tenancy.ID, query string, assignees []string, limit int) ([]string, error) {
	key := strings.ToUpper(strings.TrimSpace(query))
	members, err := memberUUIDs(assignees)
	if err != nil || key == "" || len(members) == 0 {
		return []string{}, err
	}
	return d.searchIDs(ctx, tenantID, "scoped gstin", func(ctx context.Context, q *db.Queries, tid pgtype.UUID) ([]pgtype.UUID, error) {
		return q.SearchLeadIDsByGSTINAssignedTo(ctx, db.SearchLeadIDsByGSTINAssignedToParams{TenantID: tid, Gstin: key, Assignees: members, RowLimit: int32(limit)}) //nolint:gosec // as above
	})
}
