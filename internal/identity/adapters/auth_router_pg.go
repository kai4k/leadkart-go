package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// AuthRouterPG is the Postgres-backed authentication-routing adapter.
// Satisfies the consumer-defined interface in
// internal/identity/app/command/login.go.
//
// A dedicated adapter (not a method on PersonRepository or
// MembershipRepository) because the JOIN crosses both aggregates'
// query surfaces — putting it on either repo would require a
// cross-domain import. Single indexed JOIN (persons.email UNIQUE +
// tenant_memberships partial index on active person_id) is the canonical shape; the
// Stripe-2014 materialised-view pattern is no longer needed.
type AuthRouterPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewAuthRouterPG wires the adapter against a pool and transactor.
func NewAuthRouterPG(pool *pgxpool.Pool, tx *pg.Transactor) *AuthRouterPG {
	return &AuthRouterPG{tx: tx, q: db.New(pool)}
}

// derefStr dereferences *string pointers sqlc emits for LEFT JOIN nullable
// columns. Returns "" for nil.
func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ResolveByEmail satisfies the consumer-defined `command.AuthRouter` interface.
//
// Returns:
//   - (*Person, candidates, nil) — Person found; candidates are their CURRENT (Active or
//     Inactive) memberships with each one's login (ADR 0079 amendment: a login is a
//     membership's), ordered by the company's name, with each company's status; empty when none.
//   - (nil, nil, person.ErrNotFound) — no Person for this email.
//
// One query on every branch, under TxScopePlatform so the JOIN sees tenant_memberships
// (RLS+FORCE) across tenants.
func (r *AuthRouterPG) ResolveByEmail(
	ctx context.Context,
	e email.Address,
) (*person.Person, []signin.Candidate, error) {
	var (
		p          *person.Person
		candidates []signin.Candidate
	)
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).GetPersonAndActiveMembershipsByEmail(ctx, e.String())
		if err != nil {
			return fmt.Errorf("auth router: get person+memberships: %w", err)
		}
		if len(rows) == 0 {
			return person.ErrNotFound
		}
		// The person columns are the same on every row.
		row := rows[0]
		hp, err := rowToPerson(db.IdentityPerson{
			ID:                     row.PersonID,
			Email:                  row.Email,
			FirstName:              row.FirstName,
			LastName:               row.LastName,
			IsActive:               row.IsActive,
			CreatedAt:              row.PersonCreatedAt,
			IsGloballySuspended:    row.IsGloballySuspended,
			GlobalSuspensionReason: row.GlobalSuspensionReason,
			GloballySuspendedAt:    row.GloballySuspendedAt,
			CurrentSessions:        row.CurrentSessions,
		})
		if err != nil {
			return err
		}
		p = hp
		for _, row := range rows {
			// MembershipID.Valid is the "JOIN matched" indicator; a person with no
			// current membership is one row without one.
			if !row.MembershipID.Valid {
				continue
			}
			c, err := signInCandidate(row)
			if err != nil {
				return err
			}
			candidates = append(candidates, c)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return p, candidates, nil
}

// signInCandidate maps one membership row of [AuthRouterPG.ResolveByEmail]: the company and the
// login (no login row, or one without a password, is the zero hash: never matched).
func signInCandidate(row db.GetPersonAndActiveMembershipsByEmailRow) (signin.Candidate, error) {
	c, err := signInCompany(row.MembershipID, row.TenantID, derefStr(row.TenantSlug), derefStr(row.TenantDisplayName), derefStr(row.TenantStatus))
	if err != nil {
		return signin.Candidate{}, err
	}
	hash, err := hashFromPg(row.PasswordHash)
	if err != nil {
		return signin.Candidate{}, err
	}
	status, err := membership.ParseStatus(derefStr(row.MembershipStatus))
	if err != nil {
		return signin.Candidate{}, fmt.Errorf("auth router: membership status: %w", err)
	}
	out := signin.Candidate{
		Company:                    c,
		Active:                     status == membership.StatusActive,
		Hash:                       hash,
		TemporaryPasswordExpiresAt: pgconv.TimeFromPg(row.TemporaryPasswordExpiresAt),
		PasswordSetAt:              pgconv.TimeFromPg(row.PasswordSetAt),
	}
	if row.SecurityStamp.Valid {
		out.Stamp = pgconv.UUIDFromPg(row.SecurityStamp).String()
	}
	if row.MustChangePassword != nil {
		out.MustChangePassword = *row.MustChangePassword
	}
	return out, nil
}

var _ query.SignInCompanyReader = (*AuthRouterPG)(nil)

// SignInState satisfies [query.SignInCompanyReader]: how many sessions the person ever opened and
// the companies they are Active in with their logins' stamps, by person id (ADR 0079 and its
// amendment: the company choice), read in one platform-scoped transaction. A person who is gone is
// [person.ErrNotFound].
func (r *AuthRouterPG) SignInState(ctx context.Context, personID person.ID) (query.SignInState, error) {
	pid, err := uuid.Parse(personID.String())
	if err != nil {
		return query.SignInState{}, fmt.Errorf("auth router: parse person id %q: %w", personID, err)
	}
	var out query.SignInState
	err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		_, err := q.GetPersonByID(ctx, pgconv.PgUUID(pid))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return person.ErrNotFound
		case err != nil:
			return fmt.Errorf("auth router: get person: %w", err)
		}
		opened, err := q.CountFamiliesForPerson(ctx, pgconv.PgUUID(pid))
		if err != nil {
			return fmt.Errorf("auth router: count sessions: %w", err)
		}
		rows, err := q.ListSignInCompaniesForPerson(ctx, pgconv.PgUUID(pid))
		if err != nil {
			return fmt.Errorf("auth router: list sign-in companies: %w", err)
		}
		companies, err := stampedCompanies(rows)
		if err != nil {
			return err
		}
		out = query.SignInState{Opened: int(opened), Companies: companies}
		return nil
	})
	if err != nil {
		return query.SignInState{}, err
	}
	return out, nil
}

// ListSignInCompanies satisfies [query.SignInCompanyLister]: the companies the person is Active
// in, with their logins' stamps, by person id (ADR 0079: the switch-company menu), read in a
// platform-scoped transaction. A person who is gone or Active nowhere has none.
func (r *AuthRouterPG) ListSignInCompanies(ctx context.Context, personID person.ID) ([]query.StampedCompany, error) {
	pid, err := uuid.Parse(personID.String())
	if err != nil {
		return nil, fmt.Errorf("auth router: parse person id %q: %w", personID, err)
	}
	var out []query.StampedCompany
	err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListSignInCompaniesForPerson(ctx, pgconv.PgUUID(pid))
		if err != nil {
			return fmt.Errorf("auth router: list sign-in companies: %w", err)
		}
		out, err = stampedCompanies(rows)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// stampedCompanies maps the company rows of the sign-in reads, each with its login's stamp (""
// when the membership has no login row).
func stampedCompanies(rows []db.ListSignInCompaniesForPersonRow) ([]query.StampedCompany, error) {
	out := make([]query.StampedCompany, 0, len(rows))
	for _, row := range rows {
		c, err := signInCompany(row.MembershipID, row.TenantID, row.TenantSlug, row.TenantDisplayName, row.TenantStatus)
		if err != nil {
			return nil, err
		}
		sc := query.StampedCompany{Company: c}
		if row.LoginStamp.Valid {
			sc.Stamp = pgconv.UUIDFromPg(row.LoginStamp).String()
		}
		out = append(out, sc)
	}
	return out, nil
}

// signInCompany maps one company row of the sign-in reads.
func signInCompany(membershipID, tenantID pgtype.UUID, slug, name, status string) (signin.Company, error) {
	ts, err := tenant.ParseStatus(status)
	if err != nil {
		return signin.Company{}, fmt.Errorf("auth router: company status: %w", err)
	}
	return signin.Company{
		MembershipID: memberid.ID(pgconv.UUIDFromPg(membershipID).String()),
		TenantID:     tenancy.ID(pgconv.UUIDFromPg(tenantID).String()),
		Slug:         slug,
		DisplayName:  name,
		TenantStatus: ts,
	}, nil
}

// CheckSessionTarget satisfies the consumer-defined `command.AuthRouter`: one plain
// SELECT (no row lock) of the membership's current status, owner and tenant and of
// that tenant's status. It joins the ambient session transaction when there is one
// (the login calls it after the person's SHARE read, in the same transaction, so it
// does not take a second pooled connection while holding the first), else it runs
// in its own platform-scoped one.
func (r *AuthRouterPG) CheckSessionTarget(ctx context.Context, id memberid.ID) (command.SessionTarget, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return command.SessionTarget{}, fmt.Errorf("auth router: parse membership id %q: %w", id, err)
	}
	var out command.SessionTarget
	run := func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetSessionTarget(ctx, pgconv.PgUUID(uid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return membership.ErrNotFound
			}
			return fmt.Errorf("auth router: get session target: %w", err)
		}
		ms, err := membership.ParseStatus(row.MembershipStatus)
		if err != nil {
			return fmt.Errorf("auth router: session target membership status: %w", err)
		}
		ts, err := tenant.ParseStatus(row.TenantStatus)
		if err != nil {
			return fmt.Errorf("auth router: session target tenant status: %w", err)
		}
		out = command.SessionTarget{
			PersonID:         person.ID(pgconv.UUIDFromPg(row.PersonID).String()),
			TenantID:         tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
			MembershipActive: ms == membership.StatusActive,
			TenantStatus:     ts,
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		err = run(ctx, tx)
	} else {
		err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, run)
	}
	if err != nil {
		return command.SessionTarget{}, err
	}
	return out, nil
}

// LoadMembership satisfies the consumer-defined `command.AuthRouter`: the fully
// hydrated membership (role assignments and permission overrides), read only
// after the password verified so the failing branches never pay for it.
func (r *AuthRouterPG) LoadMembership(ctx context.Context, id memberid.ID) (*membership.Membership, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("auth router: parse membership id %q: %w", id, err)
	}
	var m *membership.Membership
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetMembershipByID(ctx, pgconv.PgUUID(uid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return membership.ErrNotFound
			}
			return fmt.Errorf("auth router: get membership: %w", err)
		}
		roleIDs, err := loadRoleAssignments(ctx, q, uid)
		if err != nil {
			return err
		}
		granted, revoked, err := loadPermissionOverrides(ctx, q, uid)
		if err != nil {
			return err
		}
		hm, err := rowToMembership(row, roleIDs, granted, revoked)
		if err != nil {
			return err
		}
		m = hm
		return nil
	}
	// In the session transaction the read is part of it, after the login's lock.
	if tx, ok := pg.TxFromContext(ctx); ok {
		err = run(ctx, tx)
	} else {
		err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, run)
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}
