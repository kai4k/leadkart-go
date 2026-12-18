//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` already bound
//   execution.
//
// SQL-contract coverage (ADR 0062, TDL Test Pyramid):
//   - the unique one-live-purchase backstop and the buyer round trip.
//
// Round-trip + state-machine + ErrNotFound coverage lives in
// [platformleadtest.FakeRepository].

package adapters_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// seedPlatformLead inserts the parent contact (FK target) then a PlatformLead
// linked to it, returning the lead ID.
func seedPlatformLead(t *testing.T, leadRepo *adapters.PlatformLeadRepository, contactRepo *adapters.UnverifiedContactRepository, tx *pg.Transactor) platformlead.ID {
	t.Helper()
	leadID := platformlead.ID(ids.NewV7().String())
	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
	contactID := unverifiedcontact.ID(ids.NewV7().String())

	// Parent contact satisfies the platform_leads.source_contact_id FK.
	c, err := unverifiedcontact.New(contactID, fixtureForm(t), agentID, nowUTC())
	if err != nil {
		t.Fatalf("contact ctor: %v", err)
	}
	err = tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		return contactRepo.Add(ctx, c)
	})
	if err != nil {
		t.Fatalf("seed contact: %v", err)
	}

	l, err := platformlead.NewFromUnverifiedContact(leadID, contactID, fixtureForm(t), agentID, platformleadtest.Publish(), nowUTC())
	if err != nil {
		t.Fatalf("ctor: %v", err)
	}
	err = tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		return leadRepo.Add(ctx, l)
	})
	if err != nil {
		t.Fatalf("seed lead: %v", err)
	}
	return leadID
}

// TestPlatformLeadRepository_Purchase_PersistsAndHydratesBuyer exercises the
// multi-buyer purchase path end-to-end (ADR 0065): UpdateByID locks the lead,
// RecordPurchase appends a buyer, the adapter INSERTs the lead_purchases row,
// and a subsequent load re-hydrates the buyer set from the DB so the
// no-double-buy guard fires.
func TestPlatformLeadRepository_Purchase_PersistsAndHydratesBuyer(t *testing.T) {
	// arch-test:no-parallel — uses TruncateAll
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewPlatformLeadRepository(pool, tx)
	contactRepo := adapters.NewUnverifiedContactRepository(pool, tx)
	leadID := seedPlatformLead(t, repo, contactRepo, tx)

	tenantA := platformlead.TenantID(ids.NewV7().String())
	memberA := unverifiedcontact.MembershipID(ids.NewV7().String())
	purchaseID := ids.NewV7().String()

	err := repo.UpdateByID(t.Context(), leadID, func(l *platformlead.PlatformLead) (bool, error) {
		return true, platformleadtest.Buy(l, purchaseID, tenantA, memberA, 50000, nowUTC())
	})
	if err != nil {
		t.Fatalf("purchase: %v", err)
	}

	// Reload (FOR UPDATE hydrates the buyer set): the buyer must persist.
	err = repo.UpdateByID(t.Context(), leadID, func(l *platformlead.PlatformLead) (bool, error) {
		if !platformleadtest.HasBuyer(l, tenantA) {
			t.Errorf("buyer not hydrated from lead_purchases")
		}
		if l.PurchaseCount() != 1 {
			t.Errorf("PurchaseCount = %d, want 1", l.PurchaseCount())
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("reload: %v", err)
	}

	// Double-buy by the same tenant is rejected by the in-memory guard.
	err = repo.UpdateByID(t.Context(), leadID, func(l *platformlead.PlatformLead) (bool, error) {
		return true, platformleadtest.Buy(l, ids.NewV7().String(), tenantA, memberA, 50000, nowUTC())
	})
	if !errors.Is(err, platformlead.ErrAlreadyOwned) {
		t.Fatalf("expected ErrAlreadyOwned, got %v", err)
	}
}

// TestPlatformLeadRepository_DuplicatePurchase_UniqueViolation validates the
// one-live-purchase unique index backstop (ADR 0065): two inserts for
// the same (lead, tenant) raise SQLSTATE 23505 — the race-condition guard the
// adapter translates to ErrAlreadyOwned when the in-memory check is stale.
func TestPlatformLeadRepository_DuplicatePurchase_UniqueViolation(t *testing.T) {
	// arch-test:no-parallel — uses TruncateAll
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewPlatformLeadRepository(pool, tx)
	contactRepo := adapters.NewUnverifiedContactRepository(pool, tx)
	leadID := seedPlatformLead(t, repo, contactRepo, tx)

	leadUUID, _ := uuid.Parse(leadID.String())
	tenantUUID := uuid.New()
	q := db.New(pool)

	err := tx.WithinTxPgx(t.Context(), pg.TxScopePlatform, func(ctx context.Context, pgxTx pgx.Tx) error {
		qq := q.WithTx(pgxTx)
		row := func(amount int64) db.InsertLeadPurchaseParams {
			return db.InsertLeadPurchaseParams{
				ID:                    pgconv.PgUUID(uuid.New()),
				LeadID:                pgconv.PgUUID(leadUUID),
				TenantID:              pgconv.PgUUID(tenantUUID),
				CreatedByMembershipID: pgconv.PgUUID(uuid.New()),
				State:                 "pending", ListPricePaisa: amount,
				PurchasedAt: pgconv.PgRequiredTimestamp(nowUTC()),
			}
		}
		if e := qq.InsertLeadPurchase(ctx, row(50000)); e != nil {
			return e
		}
		return qq.InsertLeadPurchase(ctx, row(60000)) // same (lead, tenant) → 23505
	})

	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pg.SQLStateUniqueViolation {
		t.Fatalf("expected 23505 unique violation, got %v", err)
	}
}
