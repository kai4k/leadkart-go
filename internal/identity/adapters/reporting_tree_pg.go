// reporting_tree_pg.go — the one Postgres reading of the reporting tree (ADR 0076
// H1-H9): the single place that reads identity.tenant_memberships.reports_to for every
// module. A module may not read another module's schema, so Tasks, CRM, Orders and
// Dispatch reach the reporting tree through small interfaces bound to this reader, and
// the two binaries (cmd/api, cmd/worker) construct it the same way ([NewReportingTreePG] with
// [ReportingTreeMeterName]). Each consumer reads it through its own TeamReader-style port.
package adapters

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// reportingSubtreeSQL walks DOWN from one member through every report at any depth, left or not
// (H4). CYCLE stops a loop written by raw SQL (H9) and the depth predicate caps the walk at
// MaxReportingDepth ($3); capped marks a node at the cap that still has reports.
const reportingSubtreeSQL = `
WITH RECURSIVE tree AS (
    SELECT m.id, m.status, 0 AS depth
    FROM   identity.tenant_memberships m
    WHERE  m.tenant_id = $1 AND m.id = $2
  UNION ALL
    SELECT c.id, c.status, t.depth + 1
    FROM   identity.tenant_memberships c
    JOIN   tree t ON c.reports_to = t.id
    WHERE  c.tenant_id = $1 AND t.depth < $3::int
) CYCLE id SET is_cycle USING path
SELECT id, status, depth, is_cycle,
       (depth >= $3::int AND EXISTS (
            SELECT 1 FROM identity.tenant_memberships x
            WHERE  x.tenant_id = $1 AND x.reports_to = tree.id)) AS capped
FROM   tree
ORDER  BY depth, id
`

// ReportingAncestorsSQL walks UP from one member through every manager at any depth, left or not (H4):
// one primary-key probe per level, no subtree read. Each level reads its manager row whole (id,
// status, reports_to), so the result needs no second join back to the table: a join over the
// walked set lets a generic plan hash the company's members instead (seen on a database of many
// small companies). Each manager is a probe of the key alone (`x.id = ... LIMIT 1`, exact: id is the
// key), the company checked outside it: joined on `a.tenant_id = $1 AND a.id = ...`, a generic plan
// priced the company at 1 / n_distinct(tenant_id) (about one member beside a long tail of small
// companies) and read every level's manager out of a Materialize of the company's members
// (idx_memberships_tenant, lane CR); the LIMIT keeps the planner from flattening the probe or pushing
// the company into it. CYCLE stops a loop written by raw SQL (H9); the member themself met again on
// the way up is a cycle too (is_self); the depth predicate caps the walk at MaxReportingDepth ($3)
// and capped marks the last level when it still has a manager. Exported for the plan gate, which
// plans this exact text.
const ReportingAncestorsSQL = `
WITH RECURSIVE up AS (
    SELECT a.id, a.status, a.reports_to, 1 AS depth
    FROM   identity.tenant_memberships m
    CROSS  JOIN LATERAL (SELECT x.id, x.tenant_id, x.status, x.reports_to
                         FROM   identity.tenant_memberships x
                         WHERE  x.id = m.reports_to
                         LIMIT  1) a
    WHERE  m.tenant_id = $1 AND m.id = $2 AND a.tenant_id = $1
  UNION ALL
    SELECT a.id, a.status, a.reports_to, u.depth + 1
    FROM   up u
    CROSS  JOIN LATERAL (SELECT x.id, x.tenant_id, x.status, x.reports_to
                         FROM   identity.tenant_memberships x
                         WHERE  x.id = u.reports_to
                         LIMIT  1) a
    WHERE  u.depth < $3::int AND u.id <> $2 AND a.tenant_id = $1
) CYCLE id SET is_cycle USING path
SELECT u.id, u.status, u.depth, u.is_cycle, u.id = $2 AS is_self,
       (u.depth >= $3::int AND u.reports_to IS NOT NULL) AS capped
FROM   up u
ORDER  BY u.depth
`

// ReportingEffectiveManagerSQL walks UP from one member and returns the nearest active member above
// (H5); when none is active it falls back to an active Company Owner of the company. Each level reads
// its manager row whole (id, status, reports_to) by a probe of the key alone, the company checked
// outside it, as ReportingAncestorsSQL does: joined back on `m.id = u.id AND m.tenant_id = $1`, a
// generic plan priced the company at 1 / n_distinct(tenant_id) (about one member beside a long tail
// of small companies) and read the company's members (idx_memberships_tenant) at every level, for the
// status and for the cap (lane ST). The fallback starts from the company's Company Owner role (its
// (tenant_id, name) key), its holders by idx_role_assignments_role, each holder a key probe: the
// assignment's tenant is the role's and the member's (fk_role_assignments_role_same_tenant, the
// (membership_id, tenant_id) key), so the company's members are never read as a set. A manager
// outside the company ends the walk. Exported for the plan gate, which plans this exact text.
const ReportingEffectiveManagerSQL = `
WITH RECURSIVE up AS (
    SELECT a.id, a.status, a.reports_to, 1 AS hops
    FROM   identity.tenant_memberships m
    CROSS  JOIN LATERAL (SELECT x.id, x.tenant_id, x.status, x.reports_to
                         FROM   identity.tenant_memberships x
                         WHERE  x.id = m.reports_to
                         LIMIT  1) a
    WHERE  m.tenant_id = $1 AND m.id = $2 AND a.tenant_id = $1
  UNION ALL
    SELECT a.id, a.status, a.reports_to, u.hops + 1
    FROM   up u
    CROSS  JOIN LATERAL (SELECT x.id, x.tenant_id, x.status, x.reports_to
                         FROM   identity.tenant_memberships x
                         WHERE  x.id = u.reports_to
                         LIMIT  1) a
    WHERE  u.hops < $3::int AND a.tenant_id = $1
) CYCLE id SET is_cycle USING path
SELECT (
    SELECT id FROM (
        SELECT u.id, u.hops AS rank
        FROM   up u
        WHERE  NOT u.is_cycle AND u.id <> $2 AND u.status = 'active'
      UNION ALL
        SELECT o.id, $3::int + 1 AS rank
        FROM   identity.roles r
        JOIN   identity.role_assignments ra ON ra.role_id = r.id
        CROSS  JOIN LATERAL (SELECT x.id, x.tenant_id, x.status
                             FROM   identity.tenant_memberships x
                             WHERE  x.id = ra.membership_id
                             LIMIT  1) o
        WHERE  r.tenant_id = $1 AND r.name = 'Company Owner'
          AND  r.is_system_default AND NOT r.is_super_admin AND r.is_active
          AND  o.tenant_id = $1 AND o.status = 'active' AND o.id <> $2
    ) found
    ORDER  BY rank, id
    LIMIT  1
) AS id,
EXISTS (SELECT 1 FROM up WHERE is_cycle) AS is_cycle,
(NOT EXISTS (SELECT 1 FROM up WHERE is_cycle)
 AND EXISTS (SELECT 1 FROM up u2 WHERE u2.hops >= $3::int AND u2.reports_to IS NOT NULL)) AS capped
`

// ReportingTreePG reads the reporting tree on Postgres: Subtree, Ancestors, EffectiveManager,
// LeftMemberIDs and IsCurrentMember, each tenant-scoped.
type ReportingTreePG struct {
	tx        *pg.Transactor
	log       *slog.Logger
	truncated metric.Int64Counter
}

// NewReportingTreePG wires the reader. meter carries the counter leadkart.hierarchy.walk_truncated.
func NewReportingTreePG(tx *pg.Transactor, log *slog.Logger, meter metric.Meter) *ReportingTreePG {
	counter, err := meter.Int64Counter("leadkart.hierarchy.walk_truncated",
		metric.WithDescription("Reporting-tree walks cut short by a cycle or by the depth cap (ADR 0076 H9)"))
	if err != nil {
		log.Error("hierarchy: cannot create the walk_truncated counter", "err", err)
	}
	return &ReportingTreePG{tx: tx, log: log, truncated: counter}
}

// ReportingTreeMeterName is the OpenTelemetry meter both binaries pass to [NewReportingTreePG].
const ReportingTreeMeterName = "leadkart/hierarchy"

// Subtree satisfies the consumers' TeamReader ports.
func (r *ReportingTreePG) Subtree(ctx context.Context, tenantID tenancy.ID, memberID string) ([]hierarchy.Node, error) {
	tid, mid, err := parseTreeTenantAndMember(tenantID, memberID)
	if err != nil {
		return nil, err
	}
	out := []hierarchy.Node{}
	var cycles, capped int
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, reportingSubtreeSQL, tid, mid, int32(hierarchy.MaxReportingDepth))
		if qerr != nil {
			return fmt.Errorf("hierarchy subtree: query: %w", qerr)
		}
		defer rows.Close()
		for rows.Next() {
			var (
				id            pgtype.UUID
				status        string
				depth         int32
				isCycle, capd bool
			)
			if serr := rows.Scan(&id, &status, &depth, &isCycle, &capd); serr != nil {
				return fmt.Errorf("hierarchy subtree: scan: %w", serr)
			}
			if isCycle {
				cycles++
				continue
			}
			if capd {
				capped++
			}
			out = append(out, hierarchy.Node{ID: uuid.UUID(id.Bytes).String(), Left: status == "left", Depth: int(depth)})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	if cycles > 0 || capped > 0 {
		r.reportTruncated(ctx, tenantID, memberID, cycles, capped)
	}
	return out, nil
}

// Ancestors satisfies the consumers' TeamReader ports.
func (r *ReportingTreePG) Ancestors(ctx context.Context, tenantID tenancy.ID, memberID string) ([]hierarchy.Node, error) {
	tid, mid, err := parseTreeTenantAndMember(tenantID, memberID)
	if err != nil {
		return nil, err
	}
	out := []hierarchy.Node{}
	var cycles, capped int
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, ReportingAncestorsSQL, tid, mid, int32(hierarchy.MaxReportingDepth))
		if qerr != nil {
			return fmt.Errorf("hierarchy ancestors: query: %w", qerr)
		}
		defer rows.Close()
		for rows.Next() {
			var (
				id                    pgtype.UUID
				status                string
				depth                 int32
				isCycle, isSelf, capd bool
			)
			if serr := rows.Scan(&id, &status, &depth, &isCycle, &isSelf, &capd); serr != nil {
				return fmt.Errorf("hierarchy ancestors: scan: %w", serr)
			}
			if isCycle || isSelf {
				cycles++
				continue
			}
			if capd {
				capped++
			}
			out = append(out, hierarchy.Node{ID: uuid.UUID(id.Bytes).String(), Left: status == "left", Depth: int(depth)})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	if cycles > 0 || capped > 0 {
		r.reportTruncated(ctx, tenantID, memberID, cycles, capped)
	}
	return out, nil
}

// LeftMemberIDs lists the company's members who have left (ADR 0079; ADR 0076 L1), whose leads
// are the handover queue. An inactive member (switched off, still with the company) is not
// listed. It satisfies the CRM Directory.
func (r *ReportingTreePG) LeftMemberIDs(ctx context.Context, tenantID tenancy.ID) ([]string, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("hierarchy: parse tenant id %q: %w", tenantID, err)
	}
	out := []string{}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, `SELECT id FROM identity.tenant_memberships WHERE tenant_id = $1 AND status = 'left' ORDER BY id`, pgconv.PgUUID(tid))
		if qerr != nil {
			return fmt.Errorf("hierarchy left members: query: %w", qerr)
		}
		defer rows.Close()
		for rows.Next() {
			var id pgtype.UUID
			if serr := rows.Scan(&id); serr != nil {
				return fmt.Errorf("hierarchy left members: scan: %w", serr)
			}
			out = append(out, uuid.UUID(id.Bytes).String())
		}
		return rows.Err()
	})
	return out, err
}

// IsCurrentMember is a point lookup on the member's own row: true for an Active or Inactive
// member of the company (still with it), false for one who has left and for an id that is no
// member here. It satisfies the CRM Directory; the assignee check of an all-scope caller needs
// the one row, not the subtree.
func (r *ReportingTreePG) IsCurrentMember(ctx context.Context, tenantID tenancy.ID, memberID string) (bool, error) {
	tid, mid, err := parseTreeTenantAndMember(tenantID, memberID)
	if err != nil {
		return false, err
	}
	var current bool
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		qerr := tx.QueryRow(ctx, `SELECT status <> 'left' FROM identity.tenant_memberships WHERE tenant_id = $1 AND id = $2`, tid, mid).Scan(&current)
		if errors.Is(qerr, pgx.ErrNoRows) {
			return membership.ErrNotFound // no member here: not current
		}
		if qerr != nil {
			return fmt.Errorf("hierarchy is-current member: query: %w", qerr)
		}
		return nil
	})
	if errors.Is(err, membership.ErrNotFound) {
		return false, nil
	}
	return current, err
}

// reportTruncated is H9: the walk returned what it found; make the bad data loud.
func (r *ReportingTreePG) reportTruncated(ctx context.Context, tenantID tenancy.ID, memberID string, cycles, capped int) {
	r.log.ErrorContext(ctx, "hierarchy walk truncated: the reporting tree has a cycle or is deeper than the cap",
		"tenant_id", string(tenantID), "member_id", memberID, "cycle_rows", cycles, "capped_nodes", capped,
		"max_depth", hierarchy.MaxReportingDepth)
	if r.truncated != nil {
		r.truncated.Add(ctx, 1)
	}
}

// EffectiveManager satisfies the consumers' TeamReader ports.
func (r *ReportingTreePG) EffectiveManager(ctx context.Context, tenantID tenancy.ID, memberID string) (string, error) {
	tid, mid, err := parseTreeTenantAndMember(tenantID, memberID)
	if err != nil {
		return "", err
	}
	var out string
	var isCycle, capped bool
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var id pgtype.UUID
		qerr := tx.QueryRow(ctx, ReportingEffectiveManagerSQL, tid, mid, int32(hierarchy.MaxReportingDepth)).Scan(&id, &isCycle, &capped)
		if errors.Is(qerr, pgx.ErrNoRows) {
			return membership.ErrNotFound // no member here: nobody manages them
		}
		if qerr != nil {
			return fmt.Errorf("hierarchy effective manager: query: %w", qerr)
		}
		if id.Valid {
			out = uuid.UUID(id.Bytes).String()
		}
		return nil
	})
	if errors.Is(err, membership.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if isCycle || capped {
		r.reportTruncated(ctx, tenantID, memberID, treeBoolToInt(isCycle), treeBoolToInt(capped))
	}
	return out, nil
}

func treeBoolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func parseTreeTenantAndMember(tenantID tenancy.ID, memberID string) (tid, mid pgtype.UUID, err error) {
	t, perr := uuid.Parse(string(tenantID))
	if perr != nil {
		return tid, mid, fmt.Errorf("hierarchy: parse tenant id %q: %w", tenantID, perr)
	}
	m, perr := uuid.Parse(memberID)
	if perr != nil {
		return tid, mid, fmt.Errorf("hierarchy: parse member id %q: %w", memberID, perr)
	}
	return pgconv.PgUUID(t), pgconv.PgUUID(m), nil
}
