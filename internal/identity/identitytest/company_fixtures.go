package identitytest

import (
	"context"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
)

// EditTenant changes a company's row through the shipped read-modify-write: GetTenantByIDForUpdate
// takes the row lock, edit reshapes the full parameter set UpdateTenant writes (every column starts at
// the stored value), and UpdateTenant persists it. It is the fixture for a company that the
// registration path leaves without a GSTIN or an address, or that a test wants to blank again.
func EditTenant(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenant.ID, edit func(*db.UpdateTenantParams)) {
	t.Helper()
	id, err := pgconv.ParseUUID("tenant id", tenantID.String())
	require.NoError(t, err)
	require.NoError(t, pg.NewTransactor(pool).WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := db.New(tx)
		r, err := q.GetTenantByIDForUpdate(ctx, id)
		if err != nil {
			return err
		}
		p := db.UpdateTenantParams{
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
		edit(&p)
		return q.UpdateTenant(ctx, p)
	}), "identitytest.EditTenant(%s)", tenantID)
}

// LeaveMembership marks a membership as left now, through the shipped UpdateMembershipStatus. It
// answers an error and takes no testing.TB, because a test calls it from a hook that runs on the
// server's goroutine.
func LeaveMembership(ctx context.Context, pool *pgxpool.Pool, tenantID tenant.ID, membershipID string) error {
	id, err := pgconv.ParseUUID("membership id", membershipID)
	if err != nil {
		return err
	}
	err = pg.NewTransactor(pool).WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		return db.New(tx).UpdateMembershipStatus(ctx, db.UpdateMembershipStatusParams{ID: id, Status: "left", LeftAt: pgconv.PgRequiredTimestamp(time.Now())})
	})
	if err != nil {
		return fmt.Errorf("identitytest.LeaveMembership(%s): %w", membershipID, err)
	}
	return nil
}
