//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.
// arch-test:raw-sql-justified — seeds 30,000 accounts in one statement as the schema owner for realistic statistics; the
//   repository writes one account at a time.

package adapters_test

import (
	"context"
	"math"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// TestListLeadAccountsPage_UsesItsSortIndex plans each shipped statement of the staff's entitlement list, custom and
// generic, beside a realistic table (30,000 companies, a third with an end date, the allowance spread): each reads
// exactly its own index, with no Seq Scan and no Sort (ADR 00NN, list sort and filter).
func TestListLeadAccountsPage_UsesItsSortIndex(t *testing.T) {
	// arch-test:no-parallel — plans on one owner connection and ANALYZEs the table
	sharedPG.TruncateAll(t)
	sharedPG.GiveBack(t, pgtest.Rows{Table: "platform.lead_accounts", Where: "true"})
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	defer func() { _ = owner.Close(context.WithoutCancel(t.Context())) }()
	if _, err := owner.Exec(t.Context(), `INSERT INTO platform.lead_accounts (tenant_id, company_name, company_slug, pricing_mode,
			allowance_total, allowance_used, ends_on, daily_cap, used_today, created_at, updated_at)
		SELECT md5('acct-' || g)::uuid, 'Company ' || md5('name-' || g), 'slug-' || g, 'complimentary',
		       100, (g * 7) % 100, CASE WHEN g % 3 = 0 THEN date '2027-01-01' + (g % 400) END, NULL, 0,
		       timestamptz '2026-01-01', timestamptz '2026-01-01'
		FROM generate_series(1, 30000) g`); err != nil {
		t.Fatalf("seed the accounts: %v", err)
	}
	sharedPG.Analyze(t, "platform.lead_accounts")

	conn, err := platformPool(t).Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	rlstest.SetSessionPlatform(t, t.Context(), conn.Conn())

	row := func(name, stmt string, named map[string]any, index string) pgtest.SortGateRow {
		// the filters off, as the reader binds them: modes and the name range NULL, the end-date pair that keeps every company
		named["no_end"], named["ends_before"] = "0001-01-01", "9999-12-31"
		named["page_size"] = int32(51)
		return pgtest.SortGateRow{
			Name: name, Statement: pgtest.ShippedStatement(t, "sql/lead_accounts.sql", stmt), Named: named, Tenant: uuid.NewString(),
			Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic}, WantIndexes: []string{index},
		}
	}
	pgtest.SortGate(t, conn.Conn(), []pgtest.SortGateRow{
		row("allowance_used:desc", "ListLeadAccountsByAllowanceUsedDesc",
			map[string]any{"cursor_num": int32(math.MaxInt32), "cursor_id": uuid.Max.String()}, "idx_platform_lead_accounts_allowance_used"),
		row("ends_on:asc dated rows", "ListLeadAccountsByEndsOnAsc",
			map[string]any{"cursor_date": "0001-01-01", "cursor_id": pagination.FirstPageIDAsc}, "idx_platform_lead_accounts_ends_on"),
		row("ends_on:asc rows with no end", "ListLeadAccountsWithoutEndAsc",
			map[string]any{"cursor_id": pagination.FirstPageIDAsc}, "lead_accounts_pkey"),
		row("company_name:asc", "ListLeadAccountsByCompanyNameAsc",
			map[string]any{"cursor_text": "", "cursor_id": pagination.FirstPageIDAsc}, "idx_platform_lead_accounts_company_name"),
	})
}
