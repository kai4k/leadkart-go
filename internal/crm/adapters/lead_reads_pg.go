package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// LeadReads is the pgx/sqlc-backed read model of the questions other modules ask of CRM's leads: who owns
// a lead, what a sale's tax needs of it, which leads a member holds and which lead a workbook key names.
// Tenant-scoped twice, like every CRM read: each statement filters tenant_id and the transaction binds
// the tenant GUC so RLS holds; it joins the transaction on ctx when there is one.
type LeadReads struct {
	tx *pg.Transactor
	q  *db.Queries
}

var (
	_ query.LeadAssignmentsReader = (*LeadReads)(nil)
	_ query.LeadPartyReader       = (*LeadReads)(nil)
	_ query.CustomerKeyReader     = (*LeadReads)(nil)
)

// NewLeadReads wires the read model.
func NewLeadReads(pool *pgxpool.Pool, tx *pg.Transactor) *LeadReads {
	return &LeadReads{tx: tx, q: db.New(pool)}
}

// leadKey parses the company and the lead; [query.ErrLeadNotFound] for an id that is no lead id (no lead has it).
func leadKey(tenantID tenancy.ID, leadID crmlead.ID) (tid, lid pgtype.UUID, err error) {
	tid, err = pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return tid, lid, fmt.Errorf("crm lead reads: %w", err)
	}
	l, perr := uuid.Parse(leadID.String())
	if perr != nil {
		return tid, lid, query.ErrLeadNotFound
	}
	return tid, pgconv.PgUUID(l), nil
}

// AssigneeOf satisfies [query.LeadAssigneeReader].
func (r *LeadReads) AssigneeOf(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) (string, error) {
	tid, lid, err := leadKey(tenantID, leadID)
	if err != nil {
		return "", err
	}
	var assignee string
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		a, qerr := r.q.WithTx(tx).GetCrmLeadAssignee(ctx, db.GetCrmLeadAssigneeParams{TenantID: tid, LeadID: lid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return query.ErrLeadNotFound
		}
		if qerr != nil {
			return fmt.Errorf("crm lead reads: assignee: %w", qerr)
		}
		if a.Valid {
			assignee = pgconv.UUIDFromPg(a).String()
		}
		return nil
	})
	return assignee, err
}

// LeadParty satisfies [query.LeadPartyReader].
func (r *LeadReads) LeadParty(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) (query.LeadParty, error) {
	tid, lid, err := leadKey(tenantID, leadID)
	if err != nil {
		return query.LeadParty{}, err
	}
	var party query.LeadParty
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetCrmLeadParty(ctx, db.GetCrmLeadPartyParams{TenantID: tid, LeadID: lid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return query.ErrLeadNotFound
		}
		if qerr != nil {
			return fmt.Errorf("crm lead reads: party: %w", qerr)
		}
		var extra crmlead.ExtraProfile
		if len(row.ExtraProfile) > 0 {
			if uerr := json.Unmarshal(row.ExtraProfile, &extra); uerr != nil {
				return fmt.Errorf("crm lead reads: party: decode extra_profile: %w", uerr)
			}
		}
		party = query.LeadParty{
			Name: row.ContactName, ContactPerson: deref(row.ContactPerson), PhoneE164: deref(row.PhoneE164), Email: extra.Email,
			AddressLine1: deref(row.AddressLine1), AddressLine2: deref(row.AddressLine2), City: row.City, District: row.District,
			StateCode: deref(row.StateCode), Pincode: row.Pincode, GSTIN: deref(row.Gstin), PAN: extra.PanNumber,
			DrugLicenceNumbers: deref(row.DrugLicenceNumbers),
		}
		return nil
	})
	return party, err
}

// IDsAssignedTo satisfies [query.LeadAssignmentsReader].
func (r *LeadReads) IDsAssignedTo(ctx context.Context, tenantID tenancy.ID, members []string) ([]string, error) {
	out := []string{}
	if len(members) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm lead reads: %w", err)
	}
	ms, err := pgconv.ParseUUIDs("member id", members)
	if err != nil {
		return nil, fmt.Errorf("crm lead reads: %w", err)
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListCrmLeadIDsAssignedTo(ctx, db.ListCrmLeadIDsAssignedToParams{TenantID: tid, MemberIds: ms})
		if qerr != nil {
			return fmt.Errorf("crm lead reads: assigned to: %w", qerr)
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

// LeadIDsBySourceKeys satisfies [query.CustomerKeyReader].
func (r *LeadReads) LeadIDsBySourceKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string]string, error) {
	out := map[string]string{}
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm lead reads: %w", err)
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListCrmLeadIDsBySourceKeys(ctx, db.ListCrmLeadIDsBySourceKeysParams{TenantID: tid, ImportKind: string(bulkimport.KindCustomers), Keys: keys})
		if qerr != nil {
			return fmt.Errorf("crm lead reads: ids by source keys: %w", qerr)
		}
		for _, row := range rows {
			out[row.SourceKey] = pgconv.UUIDFromPg(row.ID).String()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
