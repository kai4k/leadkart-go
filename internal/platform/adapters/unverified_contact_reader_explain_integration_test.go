//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` already bound
//   execution.
// arch-test:raw-sql-justified — seeds 20,000 already-handled contacts in one statement as the schema
//   owner for realistic statistics; the repository inserts one contact at a time.

package adapters_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// TestKeysetUnverifiedContactsPage_UsesIndexUnderRLS mirrors the identity
// keyset EXPLAIN gate (ADR 0038) for platform.unverified_contacts: the
// state-filtered keyset query must plan as an Index Scan on
// idx_uvc_state_created_keyset (state, created_at DESC, id DESC), not a Seq
// Scan. Runs under TxScopePlatform so RLS admits the rows.
func TestKeysetUnverifiedContactsPage_UsesIndexUnderRLS(t *testing.T) {
	// arch-test:no-parallel — full-table EXPLAIN + ANALYZE; uses TruncateAll
	sharedPG.TruncateAll(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_ = ctx // arch-test:integration-timeout-anchor
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewUnverifiedContactRepository(pool, tx)

	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())

	// 200 StateNew rows through the repository (the handled ones follow, in bulk);
	// staggered created_at gives distinct (created_at, id) keyset pairs.
	const seedCount = 200
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC).UTC()
	for i := range seedCount {
		createdAt := base.Add(time.Duration(i) * time.Second)
		form, err := leadform.New(leadform.Input{
			ContactName:    "Seed Contact",
			MobileE164:     "+91987600" + padDigits(i, 4),
			Email:          "seed" + padDigits(i, 4) + "@uvc.test",
			Pincode:        "411001",
			City:           "Pune",
			District:       "Pune",
			State:          "Maharashtra",
			HasDrugLicence: true,
			HasGst:         true,
			GstNumber:      "27AAAAA0000A1Z5",
			HasPan:         true,
			PanNumber:      "AAAAA0000A",
			BusinessType:   leadform.BusinessTypePCD,
			MedicineSystem: leadform.MedicineSystemAllopathic,
			ProductRanges:  []string{"Antibiotics"},
			DosageForms:    []string{"Tablet"},
			OrderValue:     leadform.OrderValueUpto25000,
			BuyTimeline:    leadform.BuyTimelineWithin15Days,
		})
		if err != nil {
			t.Fatalf("leadform.New %d: %v", i, err)
		}
		c, err := unverifiedcontact.New(unverifiedcontact.ID(ids.NewV7().String()), form, agentID, createdAt)
		if err != nil {
			t.Fatalf("unverifiedcontact.New %d: %v", i, err)
		}
		if err := repo.Add(t.Context(), c); err != nil {
			t.Fatalf("Add %d: %v", i, err)
		}
	}

	// Realistic statistics: the queue of new contacts is a small part of every contact ever received
	// (20,000 already verified or rejected beside the 200 new), written as the schema owner. Planned on
	// 200 rows that all match the filter, a scan and a sort cost less than the walk, and the gate held
	// only because the application role's ANALYZE was skipped and the planner guessed. The test owns the
	// table (it truncated it), so every row goes back after, with its pages and statistics.
	sharedPG.GiveBack(t, pgtest.Rows{Table: "platform.unverified_contacts", Where: "true"})
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	defer func() { _ = owner.Close(context.WithoutCancel(t.Context())) }()
	if _, err := owner.Exec(t.Context(), `INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
			has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
		SELECT gen_random_uuid(), CASE WHEN g % 4 = 0 THEN 'rejected' ELSE 'verified' END, 'Old Contact', '+9188' || lpad(g::text, 8, '0'), '411001',
		       'Pune', 'Pune', 'Maharashtra', true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days',
		       timestamptz '2025-01-01' + (g || ' minutes')::interval, gen_random_uuid()
		FROM generate_series(1, 20000) g`); err != nil {
		t.Fatalf("seed the received contacts: %v", err)
	}
	// as the owner: the application role does not own the table, and PostgreSQL skips its ANALYZE with
	// only a warning, which left the plan to whatever statistics an earlier test had left behind
	sharedPG.Analyze(t, "platform.unverified_contacts")

	// EXPLAIN runs under the platform GUC so RLS admits the rows (mirrors the
	// read path, where authn sets app.is_platform=true).
	dbtx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = dbtx.Rollback(context.Background()) }() // arch-test:context-background — cleanup must outlive test ctx

	rlstest.SetSessionPlatformLocal(t, t.Context(), dbtx)

	// Same predicate shape as sqlc's ListUnverifiedContactsPage with a
	// non-empty state filter; the first-page sentinel cursor admits every row.
	const explainSQL = `
		EXPLAIN (FORMAT JSON, ANALYZE, BUFFERS)
		SELECT id, state, rejection_reason,
		       busy_callback_at, busy_callback_end_at, platform_lead_id,
		       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
		       has_drug_licence, has_gst, gst_number, has_pan, pan_number,
		       business_type, medicine_system, product_ranges, dosage_forms,
		       order_value, buy_timeline,
		       created_at, created_by_membership_id,
		       verified_at, verified_by_membership_id,
		       rejected_at, rejected_by_membership_id
		FROM   platform.unverified_contacts
		WHERE  ($1::text = '' OR state = $1::text)
		  AND  ($2::timestamptz IS NULL
		        OR (created_at, id) < ($2::timestamptz, $3::uuid))
		ORDER  BY created_at DESC, id DESC
		LIMIT  $4
	`

	sentinelTime := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	sentinelID := "ffffffff-ffff-ffff-ffff-ffffffffffff"

	var rawPlan []byte
	if err := dbtx.QueryRow(t.Context(), explainSQL,
		string(unverifiedcontact.StateNew), sentinelTime, sentinelID, int32(51),
	).Scan(&rawPlan); err != nil {
		t.Fatalf("explain: %v", err)
	}

	planText := string(rawPlan)
	t.Logf("EXPLAIN plan:\n%s", planText)

	// Guard the "planner ignored every index and scanned the table" bug; any
	// Index Scan flavour passes.
	if !strings.Contains(planText, "Index Scan") &&
		!strings.Contains(planText, "Bitmap Index Scan") {
		t.Errorf("expected plan to contain Index Scan (any flavour); got:\n%s", planText)
	}
	if strings.Contains(planText, `"Node Type": "Seq Scan"`) &&
		strings.Contains(planText, `"Relation Name": "unverified_contacts"`) {
		t.Errorf("planner fell back to Seq Scan on platform.unverified_contacts:\n%s", planText)
	}

	var parsed []map[string]any
	if err := json.Unmarshal(rawPlan, &parsed); err != nil {
		t.Fatalf("plan JSON malformed: %v", err)
	}
}

// padDigits returns n as a zero-padded width-digit string for unique mobile +
// email seeding (good for up to 10^width-1 rows).
func padDigits(n, width int) string {
	s := ""
	for i := range width {
		_ = i
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}
