// home_facts_pg.go — the Identity side of the Home summary (web contract A-1): what this
// module states about the company's people, as [homefacts.IdentityReader]. Every read is
// bounded (pending requests, primary-key probes, one count) in one tenant transaction (RLS
// binds as well as the tenant_id predicate).

package adapters

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
)

// HomeFacts is the pgx/sqlc-backed [homefacts.IdentityReader].
type HomeFacts struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ homefacts.IdentityReader = (*HomeFacts)(nil)

// NewHomeFacts wires the reader.
func NewHomeFacts(pool *pgxpool.Pool, tx *pg.Transactor) *HomeFacts {
	return &HomeFacts{tx: tx, q: db.New(pool)}
}

func fullName(first, last string) string { return strings.TrimSpace(first + " " + last) }

// PendingApprovals satisfies [homefacts.IdentityReader].
func (h *HomeFacts) PendingApprovals(ctx context.Context, tenantID tenancy.ID, callerMembershipID string, rows int) (homefacts.Approvals, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return homefacts.Approvals{}, fmt.Errorf("identity home: parse tenant id: %w", err)
	}
	caller, err := uuid.Parse(callerMembershipID)
	if err != nil {
		return homefacts.Approvals{}, fmt.Errorf("identity home: parse caller id: %w", err)
	}
	var out homefacts.Approvals
	err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		//nolint:gosec // rows is a small constant chosen by the Home
		list, qerr := h.q.WithTx(tx).HomePendingApprovals(ctx, db.HomePendingApprovalsParams{
			TenantID: pgconv.PgUUID(tid), Caller: pgconv.PgUUID(caller), RowLimit: int32(rows),
		})
		if qerr != nil {
			return fmt.Errorf("identity home: pending approvals: %w", qerr)
		}
		for _, row := range list {
			out.Count = row.Total // the same on every row
			out.Oldest = append(out.Oldest, homefacts.PendingRequest{
				ID: uuid.UUID(row.ID.Bytes).String(), RequesterName: fullName(row.FirstName, row.LastName), CreatedAt: pgconv.TimeFromPg(row.CreatedAt),
			})
		}
		return nil
	})
	return out, err
}

// MemberNames satisfies [homefacts.IdentityReader].
func (h *HomeFacts) MemberNames(ctx context.Context, tenantID tenancy.ID, membershipIDs []string) (map[string]homefacts.MemberName, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("identity home: parse tenant id: %w", err)
	}
	asked := make([]pgtype.UUID, 0, len(membershipIDs))
	for _, s := range membershipIDs {
		u, perr := uuid.Parse(s)
		if perr != nil {
			return nil, fmt.Errorf("identity home: parse membership id %q: %w", s, perr)
		}
		asked = append(asked, pgconv.PgUUID(u))
	}
	out := make(map[string]homefacts.MemberName, len(asked))
	err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		list, qerr := h.q.WithTx(tx).HomeMemberNames(ctx, db.HomeMemberNamesParams{TenantID: pgconv.PgUUID(tid), Ids: asked})
		if qerr != nil {
			return fmt.Errorf("identity home: member names: %w", qerr)
		}
		for _, row := range list {
			out[uuid.UUID(row.MembershipID.Bytes).String()] = homefacts.MemberName{
				PersonID: uuid.UUID(row.PersonID.Bytes).String(), Name: fullName(row.FirstName, row.LastName),
			}
		}
		return nil
	})
	return out, err
}

// ActiveMembers satisfies [homefacts.IdentityReader].
func (h *HomeFacts) ActiveMembers(ctx context.Context, tenantID tenancy.ID) (int64, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return 0, fmt.Errorf("identity home: parse tenant id: %w", err)
	}
	var n int64
	err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		v, qerr := h.q.WithTx(tx).HomeActiveMembers(ctx, pgconv.PgUUID(tid))
		if qerr != nil {
			return fmt.Errorf("identity home: active members: %w", qerr)
		}
		n = v
		return nil
	})
	return n, err
}
