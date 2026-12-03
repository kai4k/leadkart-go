//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` already bound
//   execution.
// arch-test:raw-sql-justified — seeds 20,000 already-handled contacts in one statement as the schema
//   owner for realistic statistics; the repository inserts one contact at a time.

package adapters_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// TestKeysetUnverifiedContactsPage_UsesIndexUnderRLS mirrors the identity
// keyset EXPLAIN gate (ADR 0038) for platform.unverified_contacts: the
// state-filtered keyset query, as it ships, must read exactly
// idx_uvc_state_created_keyset (state, created_at DESC, id DESC) in order under
// a custom and a generic plan: no Seq Scan, no Sort. Runs under platform scope
// so RLS admits the rows.
func TestKeysetUnverifiedContactsPage_UsesIndexUnderRLS(t *testing.T) {
	// arch-test:no-parallel — full-table EXPLAIN + ANALYZE; uses TruncateAll
	sharedPG.TruncateAll(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_ = ctx // arch-test:integration-timeout-anchor
	pool := platformPool(t)
	// 200 StateNew rows through the repository (the handled ones follow, in bulk)
	seedNewContacts(t, pool, 200)
	seedHandledContacts(t, 20000)
	// as the owner: the application role does not own the table, and PostgreSQL skips its ANALYZE with
	// only a warning, which left the plan to whatever statistics an earlier test had left behind
	sharedPG.Analyze(t, "platform.unverified_contacts")

	// The statement that ships for one state's queue (ListUnverifiedContactsPageInState, read out of the
	// sqlc file), bound as the reader binds the first page: the state set, the maximum sentinel cursor.
	// Planned custom and generic, under the platform GUC so RLS admits the rows (the read path's authn
	// sets app.is_platform=true), in a transaction of its own per mode. Under a generic plan the catch-all
	// ListUnverifiedContactsPage (`$1 = '' OR state = $1`) scanned and sorted the whole table.
	st := pgtest.ShippedStatement(t, "sql/unverified_contacts.sql", "ListUnverifiedContactsPageInState")
	args := st.Args(t, nil, map[string]any{
		"state": string(unverifiedcontact.StateNew), "cursor_at": pagination.FirstPageSortValue(), "cursor_id": uuid.Max.String(), "page_size": int32(51),
	})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, args...) },
	} {
		dbtx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		rlstest.SetSessionPlatformLocal(t, t.Context(), dbtx)
		got, err := plan(dbtx)
		if rerr := dbtx.Rollback(context.WithoutCancel(t.Context())); rerr != nil {
			t.Fatalf("rollback: %v", rerr)
		}
		if err != nil {
			t.Fatalf("%s plan of the shipped ListUnverifiedContactsPageInState: %v", mode, err)
		}
		if read := pgtest.IndexNames(got); !slices.Equal(read, []string{"idx_uvc_state_created_keyset"}) {
			t.Errorf("%s plan reads %v, want exactly idx_uvc_state_created_keyset:\n%s", mode, read, got)
		}
		if strings.Contains(got, `"Node Type": "Seq Scan"`) || strings.Contains(got, `"Node Type": "Sort"`) {
			t.Errorf("%s plan scans the table or sorts the queue:\n%s", mode, got)
		}
	}
}

// The reader pages one state's queue through its own statement and every state through the general
// one, newest first, each row once across pages.
func TestUnverifiedContactReader_PagesOneStateAndEveryState(t *testing.T) {
	// arch-test:no-parallel — owns the table (TruncateAll)
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	reader := adapters.NewUnverifiedContactReader(pool, pg.NewTransactor(pool))
	newIDs := seedNewContacts(t, pool, 3) // oldest first
	seedHandledContacts(t, 2)
	ids := func(vs []query.UnverifiedContactView) []string {
		out := []string{}
		for _, v := range vs {
			out = append(out, v.ID)
		}
		return out
	}
	page := func(state string, cursor pagination.Cursor, size int) []query.UnverifiedContactView {
		t.Helper()
		got, err := reader.ListUnverifiedContactsPage(t.Context(), state, cursor, size)
		if err != nil {
			t.Fatalf("list %q: %v", state, err)
		}
		return got
	}
	next := func(v query.UnverifiedContactView) pagination.Cursor {
		at, err := time.Parse(time.RFC3339Nano, v.CreatedAt)
		if err != nil {
			t.Fatalf("parse %q: %v", v.CreatedAt, err)
		}
		return pagination.Cursor{SortValue: at, ID: v.ID}
	}

	first := page(string(unverifiedcontact.StateNew), pagination.Cursor{}, 2)
	if got, want := ids(first), []string{newIDs[2], newIDs[1]}; !slices.Equal(got, want) {
		t.Fatalf("first page of the new queue = %v, want %v", got, want)
	}
	if got, want := ids(page(string(unverifiedcontact.StateNew), next(first[1]), 2)), []string{newIDs[0]}; !slices.Equal(got, want) {
		t.Fatalf("second page of the new queue = %v, want %v", got, want)
	}
	all := page("", pagination.Cursor{}, 10)
	if len(all) != 5 {
		t.Fatalf("every state lists %d contacts, want 5: %v", len(all), ids(all))
	}
	if got, want := ids(page("", next(all[1]), 10)), ids(all[2:]); !slices.Equal(got, want) {
		t.Fatalf("every state after the second = %v, want %v", got, want)
	}
}

// seedNewContacts adds n StateNew contacts through the repository, one second apart from 2026-06-01
// (distinct (created_at, id) keyset pairs), and returns their ids, oldest first.
func seedNewContacts(t *testing.T, pool *pgxpool.Pool, n int) []string {
	t.Helper()
	repo := adapters.NewUnverifiedContactRepository(pool, pg.NewTransactor(pool))
	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	out := make([]string, 0, n)
	for i := range n {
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
		out = append(out, c.ID().String())
	}
	return out
}

// seedHandledContacts writes n already verified or rejected contacts (created in 2025, before every
// new one) as the schema owner, and gives the whole table back when the test ends: the tests that call
// it own the table (TruncateAll). Realistic statistics: the queue of new contacts is a small part of
// every contact ever received. Planned on 200 rows that all matched the filter, a scan and a sort cost
// less than the walk, and the gate held only because the application role's ANALYZE was skipped.
func seedHandledContacts(t *testing.T, n int) {
	t.Helper()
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
		FROM generate_series(1, $1::int) g`, n); err != nil {
		t.Fatalf("seed the handled contacts: %v", err)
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
