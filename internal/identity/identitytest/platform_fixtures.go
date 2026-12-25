package identitytest

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
)

// AsPlatform runs fn with the shipped identity queries inside one platform-scope transaction (the
// RLS tables are visible across companies), commits when fn succeeds, and returns fn's error so a
// test can assert a refusal. It holds no SQL of its own: every statement is a sqlc query.
func AsPlatform(ctx context.Context, t testing.TB, pool *pgxpool.Pool, fn func(ctx context.Context, q *db.Queries) error) error {
	t.Helper()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	rlstest.SetSessionPlatformLocal(t, ctx, tx)
	if err := fn(ctx, db.New(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MustAsPlatform is AsPlatform that fails the test on any error.
func MustAsPlatform(ctx context.Context, t testing.TB, pool *pgxpool.Pool, fn func(ctx context.Context, q *db.Queries) error) {
	t.Helper()
	require.NoError(t, AsPlatform(ctx, t, pool, fn))
}

// UUID parses a canonical UUID string into the pgtype the sqlc queries take.
func UUID(t testing.TB, s string) pgtype.UUID {
	t.Helper()
	u, err := pgconv.ParseUUID("uuid", s)
	require.NoError(t, err)
	return u
}

// GrantOverride makes a membership's override of one permission exactly (kind, no expiry): the
// per-membership override set holds a permission at most once, so an existing row is replaced by
// deleting the set and reinserting it with the changed entry.
func GrantOverride(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, membershipID, permission, kind string) {
	t.Helper()
	tid, mid := UUID(t, tenantID.String()), UUID(t, membershipID)
	MustAsPlatform(ctx, t, pool, func(ctx context.Context, q *db.Queries) error {
		cur, err := q.ListPermissionOverridesByMembership(ctx, mid)
		if err != nil {
			return err
		}
		if err := q.DeletePermissionOverridesByMembership(ctx, mid); err != nil {
			return err
		}
		now := pgconv.PgRequiredTimestamp(time.Now())
		for _, o := range cur {
			if o.PermissionName == permission {
				continue
			}
			if err := q.InsertPermissionOverride(ctx, db.InsertPermissionOverrideParams(o)); err != nil {
				return err
			}
		}
		if err := q.InsertPermissionOverride(ctx, db.InsertPermissionOverrideParams{
			MembershipID: mid, PermissionName: permission, Kind: kind, TenantID: tid, UpdatedAt: now,
		}); err != nil {
			return err
		}
		// read the planted row back: a stale-data test is only meaningful if the stale row is really there
		held, err := q.ListPermissionOverridesByMembership(ctx, mid)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(held, func(o db.IdentityMembershipPermissionOverride) bool {
			return o.PermissionName == permission && o.Kind == kind
		}) {
			return fmt.Errorf("override %s/%s of %s was not stored", permission, kind, membershipID)
		}
		return nil
	})
}

// AddRolePermission appends a permission constant to a role's permission list (no-op when held).
func AddRolePermission(ctx context.Context, t testing.TB, pool *pgxpool.Pool, roleID, permission string) {
	t.Helper()
	id := UUID(t, roleID)
	MustAsPlatform(ctx, t, pool, func(ctx context.Context, q *db.Queries) error {
		r, err := q.GetRoleByID(ctx, id)
		if err != nil {
			return err
		}
		var perms []string
		if err := json.Unmarshal(r.Permissions, &perms); err != nil {
			return err
		}
		if !slices.Contains(perms, permission) {
			perms = append(perms, permission)
		}
		raw, err := json.Marshal(perms)
		if err != nil {
			return err
		}
		return q.UpdateRole(ctx, db.UpdateRoleParams{
			ID: r.ID, Name: r.Name, HierarchyLevel: r.HierarchyLevel, Permissions: raw, IsActive: r.IsActive,
		})
	})
}

// ForceTenantStatus writes a company's status through the shipped UpdateTenant and returns the
// database's answer, so a test can assert a CHECK refusal.
func ForceTenantStatus(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, status string, clearActivatedAt bool) error {
	t.Helper()
	id := UUID(t, tenantID.String())
	return AsPlatform(ctx, t, pool, func(ctx context.Context, q *db.Queries) error {
		r, err := q.GetTenantByID(ctx, id)
		if err != nil {
			return err
		}
		p := tenantParams(r)
		p.Status = status
		if clearActivatedAt {
			p.ActivatedAt = pgtype.Timestamptz{}
		}
		return q.UpdateTenant(ctx, p)
	})
}

func tenantParams(r db.IdentityTenant) db.UpdateTenantParams {
	return db.UpdateTenantParams{
		ID: r.ID, LegalName: r.LegalName, DisplayName: r.DisplayName, Status: r.Status,
		ActivatedAt: r.ActivatedAt, SuspendedAt: r.SuspendedAt, GstNumber: r.GstNumber, PanNumber: r.PanNumber,
		AdminPhone: r.AdminPhone, AdminAddressStreet: r.AdminAddressStreet, AdminAddressCity: r.AdminAddressCity,
		AdminAddressDistrict: r.AdminAddressDistrict, AdminAddressState: r.AdminAddressState,
		AdminAddressStateCode: r.AdminAddressStateCode, AdminAddressPincode: r.AdminAddressPincode,
		PasswordMinLength: r.PasswordMinLength, PasswordRequireUppercase: r.PasswordRequireUppercase,
		PasswordRequireLowercase: r.PasswordRequireLowercase, PasswordRequireDigit: r.PasswordRequireDigit,
		PasswordRequireSymbol: r.PasswordRequireSymbol, PasswordMaxFailedAttempts: r.PasswordMaxFailedAttempts,
		PasswordLockoutMinutes: r.PasswordLockoutMinutes, Locale: r.Locale, TimeZone: r.TimeZone,
		DateFormat: r.DateFormat, Currency: r.Currency, Version: r.Version,
	}
}

// SetMembershipStatus writes a member's status through the shipped UpdateMembershipStatus. leftAt
// stays unset (NULL) so a status other than the leaver flow's is reproduced exactly.
func SetMembershipStatus(ctx context.Context, t testing.TB, pool *pgxpool.Pool, membershipID, status string) {
	t.Helper()
	MustAsPlatform(ctx, t, pool, func(ctx context.Context, q *db.Queries) error {
		return q.UpdateMembershipStatus(ctx, db.UpdateMembershipStatusParams{ID: UUID(t, membershipID), Status: status})
	})
}
