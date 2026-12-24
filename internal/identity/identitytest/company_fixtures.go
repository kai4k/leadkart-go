package identitytest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
)

// EditTenant changes a company's row through the shipped read-modify-write: GetTenantByIDForUpdate
// takes the row lock, edit reshapes the full parameter set UpdateTenant writes (every column starts at
// the stored value), and UpdateTenant persists it. It is the fixture for a company that the
// registration path leaves without a GSTIN or an address, or that a test wants to blank again.
func EditTenant(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, edit func(*db.UpdateTenantParams)) {
	t.Helper()
	id, err := pgconv.ParseUUID("tenant id", tenantID.String())
	require.NoError(t, err)
	require.NoError(t, pg.NewTransactor(pool).WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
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
