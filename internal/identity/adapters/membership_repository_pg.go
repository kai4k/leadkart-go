package adapters

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	integrationevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// permission-override kind constants — mirror of the
// CHECK (kind IN ('granted', 'revoked')) in migration 20260507000002.
const (
	overrideKindGranted = "granted"
	overrideKindRevoked = "revoked"
)

// MembershipRepository is the pgx/sqlc-backed [membership.Repository].
// tenant_memberships is RLS+FORCE; the tenant methods run under
// TxScopeTenant, the cross-tenant reads of a person's memberships
// (ListActiveForPerson, ListAllForPerson) under TxScopePlatform.
//
// Login does NOT read through this repository — it goes through
// [adapters.AuthRouterPG] (single-roundtrip JOIN).
type MembershipRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewMembershipRepository wires the repository against a pool + transactor.
func NewMembershipRepository(pool *pgxpool.Pool, tx *pg.Transactor) *MembershipRepository {
	return &MembershipRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [membership.Repository]. Joins an ambient UoW tx when
// present; otherwise opens a tenant-scoped tx (caller must bind tenancy
// on ctx). Surfaces a second membership in the same tenant as
// [membership.ErrAlreadyMember].
func (r *MembershipRepository) Add(ctx context.Context, m *membership.Membership) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, m)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(m.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, m)
	})
}

// addOnTx writes the membership row, profile, role_assignments, and
// permission_overrides, then drains events. Unexported.
func (r *MembershipRepository) addOnTx(ctx context.Context, tx pgx.Tx, m *membership.Membership) error {
	q := r.q.WithTx(tx)
	if err := insertMembershipRow(ctx, q, m); err != nil {
		return err
	}
	if err := persistMembershipProfile(ctx, q, m); err != nil {
		return err
	}
	if err := replaceRoleAssignments(ctx, q, m); err != nil {
		return err
	}
	if err := replacePermissionOverrides(ctx, q, m); err != nil {
		return err
	}
	return drainMembershipEvents(ctx, tx, m)
}

// AddMany satisfies [membership.Repository]: the memberships of one tenant in ONE multi-row
// statement and their role assignments in a second (INSERT ... SELECT FROM unnest; never COPY,
// which row-level security refuses), in the ambient unit of work or a tenant-scoped transaction
// of its own. Their [membership.Registered] events drain as ONE batched integration event; a
// membership with any other change is refused (this path would lose it). A person already in the tenant is
// [membership.ErrAlreadyMember] and the statement writes nothing.
func (r *MembershipRepository) AddMany(ctx context.Context, tenantID tenancy.ID, ms []*membership.Membership) error {
	if len(ms) == 0 {
		return nil
	}
	rows, roles, err := insertMembershipsParams(tenantID, ms)
	if err != nil {
		return err
	}
	return r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if err := q.InsertMemberships(ctx, rows); err != nil {
			if isUniqueViolationOf(err, constraintMembershipsPersonTenant) {
				return membership.ErrAlreadyMember
			}
			if isUniqueViolationOf(err, constraintMembershipsTenantMobile) {
				return membership.ErrMobileTaken
			}
			return fmt.Errorf("membership repo: insert many: %w", err)
		}
		if len(roles.MembershipIds) > 0 {
			if err := q.InsertRoleAssignments(ctx, roles); err != nil {
				return fmt.Errorf("membership repo: insert many role assignments: %w", err)
			}
		}
		return drainMembershipEvents(ctx, tx, ms...)
	})
}

// insertMembershipsParams is the column arrays of [MembershipRepository.AddMany]: one element
// per membership for the rows, one per (membership, role) for the assignments.
func insertMembershipsParams(tenantID tenancy.ID, ms []*membership.Membership) (db.InsertMembershipsParams, db.InsertRoleAssignmentsParams, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return db.InsertMembershipsParams{}, db.InsertRoleAssignmentsParams{}, fmt.Errorf("membership repo: %w", err)
	}
	n := len(ms)
	rows := db.InsertMembershipsParams{
		TenantID: tid, Ids: make([]pgtype.UUID, 0, n), PersonIds: make([]pgtype.UUID, 0, n), Statuses: make([]string, 0, n),
		JoinedAts: make([]pgtype.Timestamptz, 0, n), CreatedBys: make([]pgtype.UUID, 0, n), ImportIds: make([]pgtype.UUID, 0, n),
		ReportsTos:        make([]pgtype.UUID, 0, n),
		Mobiles:           make([]string, 0, n),
		MobileSetByAdmins: make([]bool, 0, n),
	}
	roles := db.InsertRoleAssignmentsParams{TenantID: tid, AssignedAt: pgconv.PgRequiredTimestamp(time.Now().UTC())}
	for _, m := range ms {
		if m.TenantID() != tenantID {
			return db.InsertMembershipsParams{}, db.InsertRoleAssignmentsParams{}, fmt.Errorf("membership repo: insert many: a membership of %s in the batch of %s", m.TenantID(), tenantID)
		}
		if !m.OnlyRegisteredPending() {
			return db.InsertMembershipsParams{}, db.InsertRoleAssignmentsParams{}, fmt.Errorf("membership repo: insert many: membership %s has events this path would lose", m.ID())
		}
		if m.Designation() != "" || m.Department() != "" || m.StatusMessage() != "" || len(m.GrantedPermissions()) > 0 || len(m.RevokedPermissions()) > 0 {
			return db.InsertMembershipsParams{}, db.InsertRoleAssignmentsParams{}, fmt.Errorf("membership repo: insert many: membership %s has a profile or permission overrides this path would lose", m.ID())
		}
		id, err := pgconv.ParseUUID("membership id", m.ID().String())
		if err != nil {
			return db.InsertMembershipsParams{}, db.InsertRoleAssignmentsParams{}, fmt.Errorf("membership repo: %w", err)
		}
		pid, err := pgconv.ParseUUID("person id", m.PersonID().String())
		if err != nil {
			return db.InsertMembershipsParams{}, db.InsertRoleAssignmentsParams{}, fmt.Errorf("membership repo: %w", err)
		}
		var optional [3]pgtype.UUID
		for i, f := range []struct{ what, raw string }{
			{"created by", m.CreatedBy().String()}, {"import id", m.ImportID()}, {"reports to", m.ReportsTo().String()},
		} {
			if optional[i], err = optionalUUID(f.what, f.raw); err != nil {
				return db.InsertMembershipsParams{}, db.InsertRoleAssignmentsParams{}, fmt.Errorf("membership repo: %w", err)
			}
		}
		rows.Ids = append(rows.Ids, id)
		rows.PersonIds = append(rows.PersonIds, pid)
		rows.Statuses = append(rows.Statuses, m.Status().String())
		rows.JoinedAts = append(rows.JoinedAts, pgconv.PgRequiredTimestamp(m.JoinedAt()))
		rows.CreatedBys = append(rows.CreatedBys, optional[0])
		rows.ImportIds = append(rows.ImportIds, optional[1])
		rows.ReportsTos = append(rows.ReportsTos, optional[2])
		rows.Mobiles = append(rows.Mobiles, m.Mobile())
		rows.MobileSetByAdmins = append(rows.MobileSetByAdmins, m.MobileSetByAdmin())
		for _, rid := range m.RoleAssignments() {
			ru, err := pgconv.ParseUUID("role id", rid.String())
			if err != nil {
				return db.InsertMembershipsParams{}, db.InsertRoleAssignmentsParams{}, fmt.Errorf("membership repo: %w", err)
			}
			roles.MembershipIds = append(roles.MembershipIds, id)
			roles.RoleIds = append(roles.RoleIds, ru)
		}
	}
	return rows, roles, nil
}

// ListByEmails satisfies [membership.Repository]: one statement, the tenant an explicit
// predicate (the import's platform-scoped unit of work bypasses row-level security), then the
// per-row hydration the other list methods do.
func (r *MembershipRepository) ListByEmails(ctx context.Context, tenantID tenancy.ID, es []email.Address) ([]membership.MemberByEmail, error) {
	if len(es) == 0 {
		return nil, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("membership repo: list by emails: %w", err)
	}
	addrs := make([]string, 0, len(es))
	for _, e := range es {
		addrs = append(addrs, e.String())
	}
	var out []membership.MemberByEmail
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		found, err := q.ListMembershipsByEmailsInTenant(ctx, db.ListMembershipsByEmailsInTenantParams{TenantID: tid, Emails: addrs})
		if err != nil {
			return fmt.Errorf("membership repo: list by emails: %w", err)
		}
		rows := make([]db.IdentityTenantMembership, 0, len(found))
		for _, f := range found {
			rows = append(rows, db.IdentityTenantMembership{
				ID: f.ID, PersonID: f.PersonID, TenantID: f.TenantID, Status: f.Status, JoinedAt: f.JoinedAt, LeftAt: f.LeftAt,
				Designation: f.Designation, Department: f.Department, StatusMessage: f.StatusMessage, ReportsTo: f.ReportsTo,
				CreatedByMembershipID: f.CreatedByMembershipID, ImportID: f.ImportID, Mobile: f.Mobile, MobileSetByAdmin: f.MobileSetByAdmin,
				JoinedOn: f.JoinedOn, EmploymentType: f.EmploymentType,
			})
		}
		hydrated, err := hydrateMemberships(ctx, q, rows)
		if err != nil {
			return err
		}
		out = make([]membership.MemberByEmail, 0, len(found))
		for i, f := range found {
			addr, err := email.New(f.Email)
			if err != nil {
				return fmt.Errorf("membership repo: list by emails: hydrate email %q: %w", f.Email, err)
			}
			out = append(out, membership.MemberByEmail{Email: addr, Membership: hydrated[i]})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListCurrentRefsForPersons satisfies [membership.Repository]: one statement for every person
// under the platform scope. It joins the caller's unit of work only when that is platform-scoped
// (the import's is) and refuses a tenant-scoped one ([pg.ErrJoinNotPlatformTx]), where row-level
// security would confine the answer to one tenant; without one it opens a platform-scoped
// transaction.
func (r *MembershipRepository) ListCurrentRefsForPersons(ctx context.Context, personIDs []person.ID) (map[person.ID][]membership.Ref, error) {
	out := map[person.ID][]membership.Ref{}
	if len(personIDs) == 0 {
		return out, nil
	}
	pids := make([]string, 0, len(personIDs))
	for _, id := range personIDs {
		pids = append(pids, id.String())
	}
	uids, err := pgconv.ParseUUIDs("person id", pids)
	if err != nil {
		return nil, fmt.Errorf("membership repo: current refs for persons: %w", err)
	}
	err = r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListCurrentRefsForPersons(ctx, uids)
		if err != nil {
			return fmt.Errorf("membership repo: current refs for persons: %w", err)
		}
		for _, row := range rows {
			status, err := membership.ParseStatus(row.Status)
			if err != nil {
				return fmt.Errorf("membership repo: current refs for persons: %w", err)
			}
			pid := person.ID(pgconv.UUIDFromPg(row.PersonID).String())
			out[pid] = append(out[pid], membership.Ref{
				ID:       memberid.ID(pgconv.UUIDFromPg(row.ID).String()),
				TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
				Status:   status,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// runInTxTenant joins an ambient UoW tx when present, else opens a
// tenant-scoped tx bound to tenantID (ADR 0067 Phase-4 UoW-join contract).
func (r *MembershipRepository) runInTxTenant(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), fn)
}

// UpdateByID satisfies [membership.Repository]. Loads the membership under the
// row lock (FOR NO KEY UPDATE), so every writer of one membership serialises
// and the snapshot it persists was read after the previous writer committed.
// Persists full aggregate state (status, profile, role_assignments,
// permission_overrides) under replace-all semantics, then drains events.
//
// Lock order: the authority commands take the tenant advisory lock FIRST and
// then this row lock; every other writer takes only this one row lock. A
// transaction holding a membership row lock never waits for the advisory lock
// or for another membership row (the multi-row writers all hold the advisory
// lock), so the waits-for graph has no cycle.
func (r *MembershipRepository) UpdateByID(
	ctx context.Context,
	tenantID tenancy.ID,
	id memberid.ID,
	updateFn func(*membership.Membership) (bool, error),
) error {
	return r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		m, err := loadMembershipForUpdate(ctx, q, id)
		if err != nil {
			return err
		}
		personBefore := m.PersonID()
		shouldPersist, err := updateFn(m)
		if err != nil {
			return err
		}
		if !shouldPersist {
			return nil
		}
		if m.PersonID() != personBefore {
			if err := persistMembershipPerson(ctx, q, m); err != nil {
				return err
			}
		}
		if err := persistMembershipStatus(ctx, q, m); err != nil {
			return err
		}
		if err := persistMembershipProfile(ctx, q, m); err != nil {
			return err
		}
		if err := replaceRoleAssignments(ctx, q, m); err != nil {
			return err
		}
		if err := replacePermissionOverrides(ctx, q, m); err != nil {
			return err
		}
		return drainMembershipEvents(ctx, tx, m)
	})
}

// GetByID satisfies [membership.Repository]. Returns [membership.ErrNotFound]
// when no row matches or the row is RLS-hidden by a different tenant scope.
func (r *MembershipRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (*membership.Membership, error) {
	var out *membership.Membership
	err := r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		m, err := loadMembership(ctx, r.q.WithTx(tx), id)
		if err != nil {
			return err
		}
		out = m
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetActiveForPersonInTenant satisfies [membership.Repository]: the person's
// Active membership in tenantID, fully hydrated, under the tenant's scope, or
// [membership.ErrNotFound].
func (r *MembershipRepository) GetActiveForPersonInTenant(
	ctx context.Context,
	tenantID tenancy.ID,
	personID person.ID,
) (*membership.Membership, error) {
	pid, err := parsePersonIDForMembership(personID)
	if err != nil {
		return nil, err
	}
	tid, err := parseTenantIDForMembership(tenantID)
	if err != nil {
		return nil, err
	}
	var out *membership.Membership
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetActiveMembershipByPersonAndTenant(ctx, db.GetActiveMembershipByPersonAndTenantParams{
			PersonID: pgconv.PgUUID(pid),
			TenantID: pgconv.PgUUID(tid),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return membership.ErrNotFound
			}
			return fmt.Errorf("membership repo: get active in tenant: %w", err)
		}
		hydrated, err := hydrateMemberships(ctx, q, []db.IdentityTenantMembership{row})
		if err != nil {
			return err
		}
		out = hydrated[0]
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListActiveForPerson satisfies [membership.Repository]: every Active
// membership of the person across tenants, ordered by tenant, fully hydrated.
// Platform-scoped (bypasses RLS); an empty slice when there is none.
func (r *MembershipRepository) ListActiveForPerson(
	ctx context.Context,
	personID person.ID,
) ([]*membership.Membership, error) {
	uid, err := parsePersonIDForMembership(personID)
	if err != nil {
		return nil, err
	}
	var out []*membership.Membership
	err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListActiveMembershipsForPerson(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return fmt.Errorf("membership repo: list active for person: %w", err)
		}
		var herr error
		out, herr = hydrateMemberships(ctx, q, rows)
		return herr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListForTenant satisfies [membership.Repository]. The query filters on tenantID
// itself, so it answers the same inside a platform-scope transaction.
func (r *MembershipRepository) ListForTenant(
	ctx context.Context,
	tenantID tenancy.ID,
) ([]*membership.Membership, error) {
	tid, err := parseTenantIDForMembership(tenantID)
	if err != nil {
		return nil, err
	}
	var out []*membership.Membership
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		hydrated, err := q.ListMembershipsInCurrentTenant(ctx, pgconv.PgUUID(tid))
		if err != nil {
			return fmt.Errorf("membership repo: list for tenant: %w", err)
		}
		// N+2 hydration per row; acceptable for this admin-path listing.
		var herr error
		out, herr = hydrateMemberships(ctx, q, hydrated)
		return herr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetByIDs satisfies [membership.Repository]: one indexed read for all ids plus
// the per-row hydration ListForTenant does.
func (r *MembershipRepository) GetByIDs(
	ctx context.Context,
	tenantID tenancy.ID,
	ids []memberid.ID,
) ([]*membership.Membership, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	uids := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		u, err := uuid.Parse(id.String())
		if err != nil {
			return nil, fmt.Errorf("membership repo: parse id %q: %w", id, err)
		}
		uids = append(uids, pgconv.PgUUID(u))
	}
	var out []*membership.Membership
	err := r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListMembershipsByIDs(ctx, uids)
		if err != nil {
			return fmt.Errorf("membership repo: list by ids: %w", err)
		}
		var herr error
		out, herr = hydrateMemberships(ctx, q, rows)
		return herr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListReportingLinks satisfies [membership.Repository]: the memberships that are
// the manager of, or a direct report of, any of ids and are not in ids
// themselves. Two indexed lookups (reports_to, primary key) plus the per-row
// hydration the other list methods do; the result is bounded by the number of
// direct reports of ids plus the number of distinct managers of ids, never by
// the size of the tenant.
func (r *MembershipRepository) ListReportingLinks(
	ctx context.Context,
	tenantID tenancy.ID,
	ids []memberid.ID,
) ([]*membership.Membership, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	uids := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		u, err := uuid.Parse(id.String())
		if err != nil {
			return nil, fmt.Errorf("membership repo: parse id %q: %w", id, err)
		}
		uids = append(uids, pgconv.PgUUID(u))
	}
	var out []*membership.Membership
	err := r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListMembershipsLinkedTo(ctx, uids)
		if err != nil {
			return fmt.Errorf("membership repo: list reporting links: %w", err)
		}
		var herr error
		out, herr = hydrateMemberships(ctx, q, rows)
		return herr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListDirectReports satisfies [membership.Repository]: every membership of the
// tenant, any status, whose manager is managerID. One indexed query
// (idx_memberships_reports_to) plus the per-row hydration.
func (r *MembershipRepository) ListDirectReports(
	ctx context.Context,
	tenantID tenancy.ID,
	managerID memberid.ID,
) ([]*membership.Membership, error) {
	mid, err := uuid.Parse(managerID.String())
	if err != nil {
		return nil, fmt.Errorf("membership repo: parse manager id %q: %w", managerID, err)
	}
	var out []*membership.Membership
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, qerr := q.ListMembershipsReportingTo(ctx, pgconv.PgUUID(mid))
		if qerr != nil {
			return fmt.Errorf("membership repo: list direct reports: %w", qerr)
		}
		var herr error
		out, herr = hydrateMemberships(ctx, q, rows)
		return herr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetSubtreeHeight satisfies [membership.Repository]: the number of levels under id,
// any status, by a cycle-safe recursive walk capped at hierarchy.MaxReportingDepth.
func (r *MembershipRepository) GetSubtreeHeight(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (int, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return 0, fmt.Errorf("membership repo: parse id %q: %w", id, err)
	}
	var height int32
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		h, qerr := r.q.WithTx(tx).GetMembershipSubtreeHeight(ctx, db.GetMembershipSubtreeHeightParams{
			Column1: pgconv.PgUUID(uid), Column2: hierarchy.MaxReportingDepth,
		})
		if qerr != nil {
			return fmt.Errorf("membership repo: subtree height: %w", qerr)
		}
		height = h
		return nil
	})
	if err != nil {
		return 0, err
	}
	return int(height), nil
}

// GetDepths satisfies [membership.Repository]: one recursive statement for every id.
func (r *MembershipRepository) GetDepths(ctx context.Context, tenantID tenancy.ID, ids []memberid.ID) (map[memberid.ID]int, error) {
	out := make(map[memberid.ID]int, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	tid, err := parseTenantIDForMembership(tenantID)
	if err != nil {
		return nil, err
	}
	pgIDs := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		uid, err := parseMembershipID(id)
		if err != nil {
			return nil, err
		}
		pgIDs = append(pgIDs, pgconv.PgUUID(uid))
	}
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).GetMembershipDepths(ctx, db.GetMembershipDepthsParams{
			TenantID: pgconv.PgUUID(tid), Ids: pgIDs, MaxDepth: hierarchy.MaxReportingDepth,
		})
		if qerr != nil {
			return fmt.Errorf("membership repo: depths: %w", qerr)
		}
		for _, row := range rows {
			out[memberid.ID(pgconv.UUIDFromPg(row.MembershipID).String())] = int(row.Depth)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// hydrateMemberships turns membership rows into aggregates with two reads whatever len(rows) is:
// every row's role assignments in one statement, every row's permission overrides in another. The
// one place a list of rows is hydrated.
func hydrateMemberships(ctx context.Context, q *db.Queries, rows []db.IdentityTenantMembership) ([]*membership.Membership, error) {
	if len(rows) == 0 {
		return []*membership.Membership{}, nil
	}
	ids := make([]pgtype.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	roleRows, err := q.ListRoleAssignmentsByMemberships(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("membership repo: list role assignments: %w", err)
	}
	roleIDs := make(map[uuid.UUID][]role.ID, len(rows))
	for _, ra := range roleRows {
		mid := pgconv.UUIDFromPg(ra.MembershipID)
		roleIDs[mid] = append(roleIDs[mid], role.ID(pgconv.UUIDFromPg(ra.RoleID).String()))
	}
	overrideRows, err := q.ListPermissionOverridesByMemberships(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("membership repo: list permission overrides: %w", err)
	}
	overrides := make(map[uuid.UUID][]db.IdentityMembershipPermissionOverride, len(rows))
	for _, o := range overrideRows {
		mid := pgconv.UUIDFromPg(o.MembershipID)
		overrides[mid] = append(overrides[mid], o)
	}
	out := make([]*membership.Membership, 0, len(rows))
	for _, row := range rows {
		mid := pgconv.UUIDFromPg(row.ID)
		granted, revoked, err := splitPermissionOverrides(overrides[mid])
		if err != nil {
			return nil, err
		}
		roles := roleIDs[mid]
		if roles == nil {
			roles = []role.ID{}
		}
		m, err := rowToMembership(row, roles, granted, revoked)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// ListHoldingRole satisfies [membership.Repository]: every membership of the
// tenant holding roleID, one indexed query plus the per-row hydration
// ListForTenant does (holders only, not the whole tenant).
func (r *MembershipRepository) ListHoldingRole(
	ctx context.Context,
	tenantID tenancy.ID,
	roleID role.ID,
) ([]*membership.Membership, error) {
	rid, err := uuid.Parse(roleID.String())
	if err != nil {
		return nil, fmt.Errorf("membership repo: parse role id %q: %w", roleID, err)
	}
	var out []*membership.Membership
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListMembershipsHoldingRole(ctx, pgconv.PgUUID(rid))
		if err != nil {
			return fmt.Errorf("membership repo: list holding role: %w", err)
		}
		var herr error
		out, herr = hydrateMemberships(ctx, q, rows)
		return herr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListForTenantPage satisfies [membership.Repository]. Keyset-paginated
// active-only listing (ADR 0038); backed by
// idx_memberships_tenant_active_joined. limit = page_size+1 (peek-one-extra).
func (r *MembershipRepository) ListForTenantPage(
	ctx context.Context,
	tenantID tenancy.ID,
	beforeJoinedAt time.Time,
	beforeID string,
	limit int,
) ([]*membership.Membership, error) {
	beforeUUID, err := uuid.Parse(beforeID)
	if err != nil {
		return nil, fmt.Errorf("membership repo: list-page: parse before id: %w", err)
	}
	if limit <= 0 {
		return nil, fmt.Errorf("membership repo: list-page: limit must be positive (got %d)", limit)
	}
	tid, err := parseTenantIDForMembership(tenantID)
	if err != nil {
		return nil, err
	}

	var out []*membership.Membership
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		hydrated, qerr := q.ListActiveMembershipsInTenantPage(ctx, db.ListActiveMembershipsInTenantPageParams{
			TenantID:       pgconv.PgUUID(tid),
			BeforeJoinedAt: pgconv.PgRequiredTimestamp(beforeJoinedAt),
			BeforeID:       pgconv.PgUUID(beforeUUID),
			Limit:          int32(limit), //nolint:gosec // page_size capped at 200 well within int32
		})
		if qerr != nil {
			return fmt.Errorf("membership repo: list-page: %w", qerr)
		}
		// N+2 hydration per row; page_size capped at 200 bounds the cost.
		var herr error
		out, herr = hydrateMemberships(ctx, q, hydrated)
		return herr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ExistsActiveSuperAdmin satisfies [membership.Repository]. Platform-scoped;
// returns true when the tenant has at least one active Membership with
// is_super_admin=true.
func (r *MembershipRepository) ExistsActiveSuperAdmin(
	ctx context.Context,
	tenantID tenancy.ID,
) (bool, error) {
	tid, err := parseTenantIDForMembership(tenantID)
	if err != nil {
		return false, err
	}
	var found bool
	err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListSuperAdminMembershipsInTenant(ctx, pgconv.PgUUID(tid))
		if err != nil {
			return fmt.Errorf("membership repo: list super-admin in tenant: %w", err)
		}
		found = len(rows) > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

// ListAllForPerson satisfies [membership.Repository]. Platform-scoped
// cross-tenant lookup — returns all Memberships (Active + Inactive).
// Caller must be gated on Platform tier; the repo does not check.
func (r *MembershipRepository) ListAllForPerson(
	ctx context.Context,
	personID person.ID,
) ([]*membership.Membership, error) {
	uid, err := parsePersonIDForMembership(personID)
	if err != nil {
		return nil, err
	}
	var out []*membership.Membership
	err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListMembershipsForPerson(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return fmt.Errorf("membership repo: list for person: %w", err)
		}
		var herr error
		out, herr = hydrateMemberships(ctx, q, rows)
		return herr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ErrNoTx is returned by [MembershipRepository.ListCurrentRefsForPersonInTx] when
// ctx carries no unit-of-work transaction: that read exists to stay on its
// caller's connection, so it never opens one of its own.
var ErrNoTx = errors.New("identity: this membership read must run inside a UoW tx")

// platformReadRollbackTimeout bounds the rollback to the savepoint when the
// caller's context is already cancelled (the rollback is what takes the platform
// scope off the transaction again, so it is not skipped).
const platformReadRollbackTimeout = 5 * time.Second

// ListCurrentRefsForPersonInTx satisfies [membership.Repository]: the person's
// current (Active or Inactive) memberships in every tenant, read on the
// transaction ctx carries.
//
// The caller's transaction is usually scoped to ONE tenant, and row-level
// security would hide the person's memberships elsewhere. The read therefore
// runs inside a savepoint that turns the platform scope on and is then ROLLED
// BACK, on success and on error: rolling back to a savepoint restores a
// transaction-local setting to what it was before the savepoint, so the
// transaction leaves this method with exactly the scope it entered with. A pure
// read loses nothing in the rollback.
func (r *MembershipRepository) ListCurrentRefsForPersonInTx(ctx context.Context, personID person.ID) ([]membership.Ref, error) {
	uid, err := parsePersonIDForMembership(personID)
	if err != nil {
		return nil, err
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return nil, ErrNoTx
	}
	var out []membership.Ref
	err = readAsPlatformOnTx(ctx, tx, func(sp pgx.Tx) error {
		rows, err := r.q.WithTx(sp).ListCurrentMembershipRefsForPerson(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return fmt.Errorf("membership repo: list current refs for person: %w", err)
		}
		out = make([]membership.Ref, 0, len(rows))
		for _, row := range rows {
			status, err := membership.ParseStatus(row.Status)
			if err != nil {
				return fmt.Errorf("membership repo: list current refs for person: %w", err)
			}
			out = append(out, membership.Ref{
				ID:       memberid.ID(pgconv.UUIDFromPg(row.ID).String()),
				TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
				Status:   status,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// readAsPlatformOnTx runs read on tx with the platform scope on, inside a
// savepoint that is always rolled back (see ListCurrentRefsForPersonInTx, its
// only caller). When the savepoint cannot be rolled back the transaction may
// still carry the platform scope, so that is an error even if read succeeded:
// the caller must not go on. The rollback runs on a context of its own, so a
// caller's cancelled context does not skip it.
func readAsPlatformOnTx(ctx context.Context, tx pgx.Tx, read func(sp pgx.Tx) error) error {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), platformReadRollbackTimeout)
	defer cancel()
	sp, err := tx.Begin(ctx) // SAVEPOINT
	if err != nil {
		return fmt.Errorf("membership repo: platform read: savepoint: %w", err)
	}
	// Only a panic inside read reaches this one; every return has run the checked rollback below.
	defer sp.Rollback(rctx) //nolint:errcheck // after the checked rollback this is a no-op on a closed savepoint
	readErr := pg.SetPlatformOnTx(ctx, sp)
	if readErr == nil {
		readErr = read(sp)
	}
	if rerr := sp.Rollback(rctx); rerr != nil { // ROLLBACK TO SAVEPOINT
		return errors.Join(readErr, fmt.Errorf("membership repo: platform read: the scope could not be restored: %w", rerr))
	}
	return readErr
}

// ----- Helpers ---------------------------------------------------------------

// loadMembership reads the membership without locking it (read paths).
func loadMembership(ctx context.Context, q *db.Queries, id memberid.ID) (*membership.Membership, error) {
	return loadMembershipWith(ctx, q, id, false)
}

// loadMembershipForUpdate reads the membership under the row lock (writers:
// UpdateByID). Role assignments and overrides are read AFTER the lock is held,
// so a writer that waited sees what the previous writer committed.
func loadMembershipForUpdate(ctx context.Context, q *db.Queries, id memberid.ID) (*membership.Membership, error) {
	return loadMembershipWith(ctx, q, id, true)
}

// loadMembershipWith is the one load body; forUpdate picks the locking query.
func loadMembershipWith(ctx context.Context, q *db.Queries, id memberid.ID, forUpdate bool) (*membership.Membership, error) {
	uid, err := parseMembershipID(id)
	if err != nil {
		return nil, err
	}
	var row db.IdentityTenantMembership
	if forUpdate {
		row, err = q.GetMembershipByIDForUpdate(ctx, pgconv.PgUUID(uid))
	} else {
		row, err = q.GetMembershipByID(ctx, pgconv.PgUUID(uid))
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, membership.ErrNotFound
		}
		return nil, fmt.Errorf("membership repo: get by id: %w", err)
	}
	roleIDs, err := loadRoleAssignments(ctx, q, uid)
	if err != nil {
		return nil, err
	}
	granted, revoked, err := loadPermissionOverrides(ctx, q, uid)
	if err != nil {
		return nil, err
	}
	return rowToMembership(row, roleIDs, granted, revoked)
}

// loadRoleAssignments fetches the Membership's role-id list ordered by
// (assigned_at, role_id). The domain treats the slice as a set.
func loadRoleAssignments(ctx context.Context, q *db.Queries, mid uuid.UUID) ([]role.ID, error) {
	rows, err := q.ListRoleAssignmentsByMembership(ctx, pgconv.PgUUID(mid))
	if err != nil {
		return nil, fmt.Errorf("membership repo: list role assignments: %w", err)
	}
	out := make([]role.ID, 0, len(rows))
	for _, r := range rows {
		out = append(out, role.ID(pgconv.UUIDFromPg(r.RoleID).String()))
	}
	return out, nil
}

// loadPermissionOverrides splits the persisted overlay into granted +
// revoked slices. Unknown permission_name = data corruption (closed-set
// catalogue); fails loudly. Granted entries carry an optional ExpiresAt
// (zero = perpetual); revoked entries do not. ADR 0055.
func loadPermissionOverrides(
	ctx context.Context,
	q *db.Queries,
	mid uuid.UUID,
) (granted []membership.GrantedOverride, revoked []*permission.Permission, err error) {
	rows, err := q.ListPermissionOverridesByMembership(ctx, pgconv.PgUUID(mid))
	if err != nil {
		return nil, nil, fmt.Errorf("membership repo: list permission overrides: %w", err)
	}
	return splitPermissionOverrides(rows)
}

// splitPermissionOverrides is the one parse of a membership's override rows (see
// loadPermissionOverrides).
func splitPermissionOverrides(rows []db.IdentityMembershipPermissionOverride) (granted []membership.GrantedOverride, revoked []*permission.Permission, err error) {
	for _, row := range rows {
		p, err := permission.TryFromConstant(row.PermissionName)
		if err != nil {
			return nil, nil, fmt.Errorf("membership repo: unknown permission %q in row: %w",
				row.PermissionName, err)
		}
		switch row.Kind {
		case overrideKindGranted:
			// ADR 0055: ExpiresAt zero (NULL) = perpetual; non-zero = JIT-bounded.
			granted = append(granted, membership.GrantedOverride{
				Permission: p,
				ExpiresAt:  pgconv.TimeFromPg(row.ExpiresAt),
			})
		case overrideKindRevoked:
			revoked = append(revoked, p)
		default:
			return nil, nil, fmt.Errorf("membership repo: unknown override kind %q", row.Kind)
		}
	}
	return granted, revoked, nil
}

func insertMembershipRow(ctx context.Context, q *db.Queries, m *membership.Membership) error {
	mid, err := parseMembershipID(m.ID())
	if err != nil {
		return err
	}
	pid, err := parsePersonIDForMembership(m.PersonID())
	if err != nil {
		return err
	}
	tid, err := parseTenantIDForMembership(m.TenantID())
	if err != nil {
		return err
	}
	// CreatedBy is the audit chain — zero maps to NULL (migration 20260507000008
	// allows NULL for self-bootstrapped paths).
	createdBy := pgtype.UUID{}
	if cb := m.CreatedBy(); !cb.IsZero() {
		cbUUID, perr := uuid.Parse(cb.String())
		if perr != nil {
			return fmt.Errorf("membership repo: parse createdBy %q: %w", cb, perr)
		}
		createdBy = pgconv.PgUUID(cbUUID)
	}
	importID, err := optionalUUID("import id", m.ImportID())
	if err != nil {
		return fmt.Errorf("membership repo: %w", err)
	}
	err = q.InsertMembership(ctx, db.InsertMembershipParams{
		ID:                    pgconv.PgUUID(mid),
		PersonID:              pgconv.PgUUID(pid),
		TenantID:              pgconv.PgUUID(tid),
		Status:                m.Status().String(),
		JoinedAt:              pgconv.PgRequiredTimestamp(m.JoinedAt()),
		CreatedByMembershipID: createdBy,
		ImportID:              importID,
		Mobile:                pgconv.ZeroToNil(m.Mobile()),
		MobileSetByAdmin:      m.MobileSetByAdmin(),
	})
	if err != nil {
		if isUniqueViolationOf(err, constraintMembershipsPersonTenant) {
			return membership.ErrAlreadyMember
		}
		if isUniqueViolationOf(err, constraintMembershipsTenantMobile) {
			return membership.ErrMobileTaken
		}
		return fmt.Errorf("membership repo: insert: %w", err)
	}
	return nil
}

func persistMembershipStatus(ctx context.Context, q *db.Queries, m *membership.Membership) error {
	mid, err := parseMembershipID(m.ID())
	if err != nil {
		return err
	}
	err = q.UpdateMembershipStatus(ctx, db.UpdateMembershipStatusParams{
		ID:     pgconv.PgUUID(mid),
		Status: m.Status().String(),
		LeftAt: pgconv.PgTimestamp(m.LeftAt()),
	})
	if isUniqueViolationOf(err, constraintMembershipsTenantMobile) {
		return membership.ErrMobileTaken // a leaver back while another current member holds their number
	}
	if err != nil {
		return fmt.Errorf("membership repo: update status: %w", err)
	}
	return nil
}

// drainMembershipEvents writes the events of ms to the outbox in tx: their Registered facts as ONE
// batched integration event per source (an Add drains one, an AddMany its N), every other event as
// its own.
func drainMembershipEvents(ctx context.Context, tx pgx.Tx, ms ...*membership.Membership) error {
	var registered []membership.Registered
	var rest []any
	for _, m := range ms {
		for _, e := range m.PullEvents() {
			if r, ok := e.(membership.Registered); ok {
				registered = append(registered, r)
				continue
			}
			rest = append(rest, e)
		}
	}
	if len(registered) == 0 && len(rest) == 0 {
		return nil
	}
	tid, err := parseTenantIDForMembership(ms[0].TenantID())
	if err != nil {
		return err
	}
	mapped, err := mapDomainEvents(rest)
	if err != nil {
		return fmt.Errorf("membership repo: map events: %w", err)
	}
	// The registration is the first fact of a new member (the aggregate records it at New, before a
	// manager is assigned), so its batched event goes out first: a consumer never sees a manager
	// change for a member it has not seen registered.
	if len(registered) > 0 {
		batched, err := integrationevents.MembersRegistered(registered)
		if err != nil {
			return fmt.Errorf("membership repo: registered event: %w", err)
		}
		first := make([]integrationevents.Event, 0, len(batched)+len(mapped))
		for _, e := range batched {
			first = append(first, e)
		}
		mapped = append(first, mapped...)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
}

// rowToMembership hydrates the Membership aggregate from the parent row
// and child-table state (role_assignments + permission overrides).
func rowToMembership(
	row db.IdentityTenantMembership,
	roleAssignments []role.ID,
	granted []membership.GrantedOverride,
	revoked []*permission.Permission,
) (*membership.Membership, error) {
	id := memberid.ID(pgconv.UUIDFromPg(row.ID).String())
	personID := person.ID(pgconv.UUIDFromPg(row.PersonID).String())
	tenantID := tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String())

	status, err := membership.ParseStatus(row.Status)
	if err != nil {
		return nil, fmt.Errorf("membership repo: hydrate status %q: %w", row.Status, err)
	}
	reportsTo := memberid.ID("")
	if reports := pgconv.UUIDFromPg(row.ReportsTo); reports != uuid.Nil {
		reportsTo = memberid.ID(reports.String())
	}
	createdBy := memberid.ID("")
	if cb := pgconv.UUIDFromPg(row.CreatedByMembershipID); cb != uuid.Nil {
		createdBy = memberid.ID(cb.String())
	}
	importID := ""
	if row.ImportID.Valid {
		importID = pgconv.UUIDFromPg(row.ImportID).String()
	}
	return membership.UnmarshalFromDB(membership.Snapshot{
		ID:                 id,
		PersonID:           personID,
		TenantID:           tenantID,
		Status:             status,
		JoinedAt:           pgconv.TimeFromPg(row.JoinedAt),
		LeftAt:             pgconv.TimeFromPg(row.LeftAt),
		RoleAssignments:    roleAssignments,
		GrantedPermissions: granted,
		RevokedPermissions: revoked,
		Designation:        row.Designation,
		Department:         row.Department,
		StatusMessage:      row.StatusMessage,
		ReportsTo:          reportsTo,
		CreatedBy:          createdBy,
		ImportID:           importID,
		Mobile:             derefStr(row.Mobile),
		MobileSetByAdmin:   row.MobileSetByAdmin,
		JoinedOn:           pgconv.TimeFromPgDate(row.JoinedOn),
		EmploymentType:     membership.EmploymentType(row.EmploymentType),
	}), nil
}

// persistMembershipProfile writes per-tenant profile fields. Always runs;
// columns are NOT NULL DEFAULT ” so writing current values is safe.
func persistMembershipProfile(ctx context.Context, q *db.Queries, m *membership.Membership) error {
	mid, err := parseMembershipID(m.ID())
	if err != nil {
		return err
	}
	var reportsTo uuid.UUID
	if rt := m.ReportsTo(); !rt.IsZero() {
		parsed, perr := uuid.Parse(rt.String())
		if perr != nil {
			return fmt.Errorf("membership repo: parse reports_to %q: %w", rt, perr)
		}
		reportsTo = parsed
	}
	err = q.UpdateMembershipProfile(ctx, db.UpdateMembershipProfileParams{
		ID:               pgconv.PgUUID(mid),
		Designation:      m.Designation(),
		Department:       m.Department(),
		StatusMessage:    m.StatusMessage(),
		ReportsTo:        pgconv.PgUUIDOrNull(reportsTo),
		Mobile:           pgconv.ZeroToNil(m.Mobile()),
		MobileSetByAdmin: m.MobileSetByAdmin(),
		JoinedOn:         pgconv.PgDate(m.JoinedOn()),
		EmploymentType:   string(m.EmploymentType()),
	})
	if isUniqueViolationOf(err, constraintMembershipsTenantMobile) {
		return membership.ErrMobileTaken
	}
	if err != nil {
		return fmt.Errorf("membership repo: update profile: %w", err)
	}
	return nil
}

// replaceRoleAssignments replaces the Membership's role_assignments using
// replace-all semantics (DELETE + INSERT). Idempotent under retry. The
// composite FK rejects cross-tenant role IDs at the schema layer.
func replaceRoleAssignments(ctx context.Context, q *db.Queries, m *membership.Membership) error {
	mid, err := parseMembershipID(m.ID())
	if err != nil {
		return err
	}
	tid, err := parseTenantIDForMembership(m.TenantID())
	if err != nil {
		return err
	}
	if err := q.DeleteRoleAssignmentsByMembership(ctx, pgconv.PgUUID(mid)); err != nil {
		return fmt.Errorf("membership repo: clear role assignments: %w", err)
	}
	now := pgconv.PgRequiredTimestamp(time.Now().UTC())
	for _, rid := range m.RoleAssignments() {
		ruid, err := uuid.Parse(rid.String())
		if err != nil {
			return fmt.Errorf("membership repo: parse role id %q: %w", rid, err)
		}
		err = q.InsertRoleAssignment(ctx, db.InsertRoleAssignmentParams{
			MembershipID: pgconv.PgUUID(mid),
			RoleID:       pgconv.PgUUID(ruid),
			TenantID:     pgconv.PgUUID(tid),
			AssignedAt:   now,
		})
		if err != nil {
			return fmt.Errorf("membership repo: insert role assignment %q: %w", rid, err)
		}
	}
	return nil
}

// replacePermissionOverrides replaces the Membership's permission overrides
// using replace-all semantics. The PK (membership_id, permission_name)
// defends against any domain-level drift.
func replacePermissionOverrides(ctx context.Context, q *db.Queries, m *membership.Membership) error {
	mid, err := parseMembershipID(m.ID())
	if err != nil {
		return err
	}
	tid, err := parseTenantIDForMembership(m.TenantID())
	if err != nil {
		return err
	}
	if err := q.DeletePermissionOverridesByMembership(ctx, pgconv.PgUUID(mid)); err != nil {
		return fmt.Errorf("membership repo: clear permission overrides: %w", err)
	}
	now := pgconv.PgRequiredTimestamp(time.Now().UTC())
	for _, g := range m.GrantedPermissions() {
		if g.Permission == nil {
			continue
		}
		err := q.InsertPermissionOverride(ctx, db.InsertPermissionOverrideParams{
			MembershipID:   pgconv.PgUUID(mid),
			PermissionName: g.Permission.Name(),
			Kind:           overrideKindGranted,
			TenantID:       pgconv.PgUUID(tid),
			UpdatedAt:      now,
			ExpiresAt:      pgconv.PgTimestamp(g.ExpiresAt), // nil → NULL = perpetual
		})
		if err != nil {
			return fmt.Errorf("membership repo: insert granted override %q: %w", g.Permission.Name(), err)
		}
	}
	for _, p := range m.RevokedPermissions() {
		if p == nil {
			continue
		}
		err := q.InsertPermissionOverride(ctx, db.InsertPermissionOverrideParams{
			MembershipID:   pgconv.PgUUID(mid),
			PermissionName: p.Name(),
			Kind:           overrideKindRevoked,
			TenantID:       pgconv.PgUUID(tid),
			UpdatedAt:      now,
			// Revocations are permanent until re-granted; ExpiresAt stays NULL.
		})
		if err != nil {
			return fmt.Errorf("membership repo: insert revoked override %q: %w", p.Name(), err)
		}
	}
	return nil
}

func parseMembershipID(id memberid.ID) (uuid.UUID, error) {
	parsed, err := uuid.Parse(id.String())
	if err != nil {
		return uuid.Nil, fmt.Errorf("membership repo: parse id %q: %w", id, err)
	}
	return parsed, nil
}

func parsePersonIDForMembership(id person.ID) (uuid.UUID, error) {
	parsed, err := uuid.Parse(id.String())
	if err != nil {
		return uuid.Nil, fmt.Errorf("membership repo: parse person id %q: %w", id, err)
	}
	return parsed, nil
}

func parseTenantIDForMembership(id tenancy.ID) (uuid.UUID, error) {
	parsed, err := uuid.Parse(id.String())
	if err != nil {
		return uuid.Nil, fmt.Errorf("membership repo: parse tenant id %q: %w", id, err)
	}
	return parsed, nil
}

// constraintMembershipsPersonTenant is the unique index (migration 20260505000002) allowing ONE
// membership per person per tenant, whatever its status. Any rename must update this constant.
const constraintMembershipsPersonTenant = "uq_memberships_person_tenant"

// constraintMembershipsTenantMobile is the partial unique index (migration 20261214200001) allowing ONE
// member who has not left per (tenant, mobile): its violation is [membership.ErrMobileTaken].
const constraintMembershipsTenantMobile = "uq_memberships_tenant_mobile"

// ListForTenantPageByStatus satisfies [membership.Repository]. Active is the
// ADR 0038 partial-index query unchanged; inactive, left and all read the tenant's own
// rows (a switched-off or departed set is small) with the same keyset contract.
func (r *MembershipRepository) ListForTenantPageByStatus(
	ctx context.Context,
	tenantID tenancy.ID,
	filter membership.StatusFilter,
	beforeJoinedAt time.Time,
	beforeID string,
	limit int,
) ([]*membership.Membership, error) {
	if filter == membership.FilterActive {
		return r.ListForTenantPage(ctx, tenantID, beforeJoinedAt, beforeID, limit)
	}
	beforeUUID, err := uuid.Parse(beforeID)
	if err != nil {
		return nil, fmt.Errorf("membership repo: list-page-by-status: parse before id: %w", err)
	}
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("membership repo: list-page-by-status: parse tenant id: %w", err)
	}
	if limit <= 0 {
		return nil, fmt.Errorf("membership repo: list-page-by-status: limit must be positive (got %d)", limit)
	}
	var out []*membership.Membership
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		var rows []db.IdentityTenantMembership
		var qerr error
		switch filter {
		case membership.FilterInactive, membership.FilterLeft:
			rows, qerr = q.ListMembershipsWithStatusInTenantPage(ctx, db.ListMembershipsWithStatusInTenantPageParams{
				TenantID:       pgconv.PgUUID(tid),
				Status:         string(filter),
				BeforeJoinedAt: pgconv.PgRequiredTimestamp(beforeJoinedAt),
				BeforeID:       pgconv.PgUUID(beforeUUID),
				Limit:          int32(limit), //nolint:gosec // page_size capped at 200 well within int32
			})
		case membership.FilterAll:
			rows, qerr = q.ListAllMembershipsInTenantPage(ctx, db.ListAllMembershipsInTenantPageParams{
				TenantID:       pgconv.PgUUID(tid),
				BeforeJoinedAt: pgconv.PgRequiredTimestamp(beforeJoinedAt),
				BeforeID:       pgconv.PgUUID(beforeUUID),
				Limit:          int32(limit), //nolint:gosec // page_size capped at 200 well within int32
			})
		default:
			return fmt.Errorf("membership repo: list-page-by-status: unknown filter %q", filter)
		}
		if qerr != nil {
			return fmt.Errorf("membership repo: list-page-by-status: %w", qerr)
		}
		var herr error
		out, herr = hydrateMemberships(ctx, q, rows)
		return herr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// containsPattern is the LIKE pattern of "contains q" ("" for no search). The characters that mean
// something inside a LIKE pattern are escaped, so a person typing "a_b" or "50%" searches for those
// characters.
func containsPattern(q string) string {
	if q == "" {
		return ""
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
	return "%" + escaped + "%"
}

// ListForTenantPageFiltered satisfies [membership.Repository]: the users list narrowed by direct
// reports, manager state and role over the status asked for, one statement, the same keyset.
func (r *MembershipRepository) ListForTenantPageFiltered(
	ctx context.Context,
	tenantID tenancy.ID,
	f membership.ListFilter,
	afterID string,
	limit int,
) ([]*membership.Membership, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("membership repo: list-filtered: parse tenant id: %w", err)
	}
	if limit <= 0 {
		return nil, fmt.Errorf("membership repo: list-filtered: limit must be positive (got %d)", limit)
	}
	status := cmp.Or(f.Status, membership.FilterActive)
	params := db.ListMembershipsFilteredPageParams{
		TenantID:       pgconv.PgUUID(tid),
		StatusFilter:   string(status),
		ManagerFilter:  string(f.Manager),
		SearchPattern:  containsPattern(f.Query),
		Department:     f.Department,
		EmploymentType: string(f.EmploymentType),
		SortField:      string(cmp.Or(f.Sort, membership.SortAdded)),
		Descending:     !f.Ascending,
		Limit:          int32(limit), //nolint:gosec // page_size capped at 200 well within int32
	}
	if !f.ReportsTo.IsZero() {
		id, perr := uuid.Parse(f.ReportsTo.String())
		if perr != nil {
			return nil, fmt.Errorf("membership repo: list-filtered: parse reports_to: %w", perr)
		}
		params.ReportsTo = pgconv.PgUUID(id)
	}
	if f.RoleID != "" {
		id, perr := uuid.Parse(f.RoleID.String())
		if perr != nil {
			return nil, fmt.Errorf("membership repo: list-filtered: parse role id: %w", perr)
		}
		params.RoleID = pgconv.PgUUID(id)
	}
	if params.AfterID, err = optionalUUID("after id", afterID); err != nil {
		return nil, fmt.Errorf("membership repo: list-filtered: %w", err)
	}
	if params.ImportID, err = optionalUUID("import id", f.ImportID); err != nil {
		return nil, fmt.Errorf("membership repo: list-filtered: %w", err)
	}
	var out []*membership.Membership
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, qerr := q.ListMembershipsFilteredPage(ctx, params)
		if qerr != nil {
			return fmt.Errorf("membership repo: list-filtered: %w", qerr)
		}
		var herr error
		out, herr = hydrateMemberships(ctx, q, rows)
		return herr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CountByStatus satisfies [membership.Repository].
func (r *MembershipRepository) CountByStatus(ctx context.Context, tenantID tenancy.ID) (membership.StatusCounts, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return membership.StatusCounts{}, fmt.Errorf("membership repo: count by status: parse tenant id: %w", err)
	}
	var out membership.StatusCounts
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).CountMembershipsByStatusInTenant(ctx, pgconv.PgUUID(tid))
		if qerr != nil {
			return fmt.Errorf("membership repo: count by status: %w", qerr)
		}
		for _, row := range rows {
			switch row.Status {
			case membership.StatusActive.String():
				out.Active = int(row.Total)
			case membership.StatusInactive.String():
				out.Inactive = int(row.Total)
			case membership.StatusLeft.String():
				out.Left = int(row.Total)
			}
		}
		return nil
	})
	return out, err
}

// persistMembershipPerson writes the membership's new person (an email change inside the company
// moved it, ADR 0079 amendment). The person already a member of the tenant is
// [membership.ErrAlreadyMember] (the unique key of one membership per person and tenant).
func persistMembershipPerson(ctx context.Context, q *db.Queries, m *membership.Membership) error {
	id, err := uuid.Parse(m.ID().String())
	if err != nil {
		return fmt.Errorf("membership repo: parse id: %w", err)
	}
	pid, err := parsePersonIDForMembership(m.PersonID())
	if err != nil {
		return err
	}
	if err := q.UpdateMembershipPerson(ctx, db.UpdateMembershipPersonParams{ID: pgconv.PgUUID(id), PersonID: pgconv.PgUUID(pid)}); err != nil {
		if isUniqueViolation(err) {
			return membership.ErrAlreadyMember
		}
		return fmt.Errorf("membership repo: move to person: %w", err)
	}
	return nil
}

// ListCurrentByMobiles satisfies [membership.Repository]: one statement over the partial unique index,
// the tenant an explicit predicate (the team import's unit of work is platform-scoped), joining the
// ambient unit of work or a tenant-scoped transaction of its own.
func (r *MembershipRepository) ListCurrentByMobiles(ctx context.Context, tenantID tenancy.ID, mobiles []string) (map[string]membership.MobileHolder, error) {
	out := map[string]membership.MobileHolder{}
	asked := make([]string, 0, len(mobiles))
	for _, m := range mobiles {
		if m != "" {
			asked = append(asked, m)
		}
	}
	if len(asked) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("membership repo: current by mobiles: %w", err)
	}
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListCurrentMembershipsByMobiles(ctx, db.ListCurrentMembershipsByMobilesParams{TenantID: tid, Mobiles: asked})
		if err != nil {
			return fmt.Errorf("membership repo: current by mobiles: %w", err)
		}
		for _, row := range rows {
			out[row.Mobile] = membership.MobileHolder{ID: memberid.ID(pgconv.UUIDFromPg(row.ID).String()), SetByAdmin: row.MobileSetByAdmin}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
