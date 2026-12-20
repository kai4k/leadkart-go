// test_parity_arch_test.go — Principle TP: Test/Production discipline PARITY.
//
// The Test Discipline catalog (test_discipline_arch_test.go, principle
// TD) ensures tests follow their OWN canon (parallelism, t.Context,
// lifecycle). This file enforces the COMPLEMENTARY rule: every
// discipline rule that applies to production code MUST also apply to
// test code, unless the production-only scope is explicitly
// justified.
//
// The 2026-05-25 SQL-leak finding surfaced the gap: the existing 9
// sqlc arch tests scoped to non-test files via
// `walkGoFiles(..., includeTests=false, ...)`. That blanket
// exemption let 40 raw-SQL sites accumulate in test files over
// 9 waves of integration-test growth. Production was canon-clean;
// tests were the wild west.
//
// User canon mandate (2026-05-25): "Tests are supposed to test the
// code properly. No Dev and Prod test difference. Fix tests properly
// the way they should be done."
//
// Tests in this file (TP1-TP4):
//
//	TP1. TestArch_NoRawSQLInTests
//	TP2. TestArch_TestsWrapErrorsWithPercentW
//	TP3. TestArch_NoSensitiveKeysInTestLogs
//	TP4. TestArch_NoStringInterpInTestSQLConstruction
//	TPMeta. TestMeta_ProductionOnlyRulesAreJustified

package architecture_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// ----------------------------------------------------------------------------
// TP1: TestArch_NoRawSQLInTests
// ----------------------------------------------------------------------------
//
// **The smoking-gun fix.** Test files MUST NOT contain raw SQL string
// literals matching SELECT/INSERT/UPDATE/DELETE keywords. Per ADR
// 0004 + user canon mandate: all DB access goes through sqlc-generated
// queries, or through a typed test-helper package (identitytest,
// messagingtest, rlstest) that itself is the one raw-SQL site.
//
// The proximate trigger: a TD20 mechanical-sweep agent injected
// `// arch-test:ignore-err …` inside a multi-line backtick SQL
// literal because the call site was `_ = pool.QueryRow(t.Context(),
// \`<newline>SELECT ...\`).Scan(&n)`. Typed helpers eliminate the
// multi-line raw-string anti-pattern entirely — bug class becomes
// structurally impossible.
//
// **Allow-list:** the file-level `// arch-test:raw-sql-reason`
// annotation is GONE. It was a per-file escape hatch that any author
// could add unilaterally, and it absorbed ~90% of the sites the gate
// was written to catch. What remains is an enumerated map of the
// files that still seed through raw SQL, each with the exact count of
// literals it holds (rawSQLInTestsAllowList below), carried under the
// suite's one relaxation mechanism so it renders into
// KNOWN_VIOLATIONS.md. The list is a ratchet: it can only shrink.
// Asserted exactly — a file whose count grows fails, and a file whose
// count falls to zero must leave the list.
//
// **Scope: test files AND test-helper packages.** A test-helper
// package (identitytest, rlstest, pgtest, a future crmtest) is an
// ordinary non-test file whose whole job is to hold fixture SQL for
// tests. It used to be skipped by path, which moved the same hole one
// level up: SQL that left a test file to live in a helper became
// invisible instead of counted. The scope rule is therefore
// self-identifying and needs no list — a file is in scope when it is a
// test file, or when its package name ends in `test`. A new helper
// package lands inside the gate by construction, so it can never be a
// place to hide a site.
//
// Also allow-listed, by path:
//
//   - `*_explain_integration_test.go` — EXPLAIN gates (ADR 0038)
//     MUST be raw; sqlc doesn't emit EXPLAIN-wrapped queries.
//   - `internal/common/pg/migrations_test.go` and the
//     `*_migration*_integration_test.go` family — they test the goose
//     migrations, so raw SQL IS the subject.
//   - `internal/common/listsqlgen/` — its string literals ARE the SQL
//     it renders; they are compared as text and never executed.
func TestArch_NoRawSQLInTests(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)

	t.Run("sees_a_multiline_literal", func(t *testing.T) {
		// The regression this gate exists to prevent: a raw literal
		// opened on one line with the statement on the next. The old
		// line filter looked only at lines holding a quote character,
		// so it never saw these at all.
		dir := fixtureRoot(t, "TestArch_NoRawSQLInTests")
		src, err := readFileBytes(filepath.Join(dir, "multiline_literal_test.go"))
		require.NoError(t, err)
		got := sqlLiteralsIn(t, "multiline_literal_test.go", src)
		require.Len(t, got, 1, "the gate must see the multi-line raw literal")
		require.Equal(t, 19, got[0].line, "the hit is reported at the line the literal opens on")
	})

	t.Run("covers_test_helper_packages", func(t *testing.T) {
		// A helper package is where fixture SQL is supposed to live, and
		// where it went to stop being counted. The scope rule must bring
		// it back in without naming it.
		require.True(t, isTestHelperPackage("internal/crm/crmtest/crmtest.go", []byte("package crmtest\n")),
			"a package whose name ends in `test` is test support")
		require.False(t, isTestHelperPackage("internal/crm/adapters/repository.go", []byte("package adapters\n")),
			"production code is not test support")
		require.False(t, isTestHelperPackage("internal/crm/adapters/thing_test.go", []byte("package adapters_test\n")),
			"a test file is in scope as a test file, not twice")
	})

	t.Run("passes_a_typed_query", func(t *testing.T) {
		dir := fixtureRoot(t, "TestArch_NoRawSQLInTests")
		src, err := readFileBytes(filepath.Join(dir, "typed_query_test.go"))
		require.NoError(t, err)
		require.Empty(t, sqlLiteralsIn(t, "typed_query_test.go", src),
			"a test that goes through sqlc holds no raw SQL")
	})

	type violation struct {
		file string
		line int
		hit  string
	}
	seen := map[string]int{}
	reasoned := map[string]bool{}
	var violations []violation

	walkGoFiles(t, root, true, func(path string, src []byte) {
		slash := pathToSlash(path)
		if archTestFile(slash) {
			return
		}
		if !isTestFile(slash) && !isTestHelperPackage(slash, src) {
			return
		}
		if strings.HasSuffix(slash, "_explain_integration_test.go") ||
			strings.HasSuffix(slash, "/internal/common/pg/migrations_test.go") ||
			isMigrationTest(slash) {
			return
		}
		// The SQL-text generator: its strings ARE the SQL it renders,
		// compared as text and never executed.
		if strings.Contains(slash, "/internal/common/listsqlgen/") {
			return
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Errorf("rel %s: %v", path, err)
			return
		}
		rel = pathToSlash(rel)
		reasoned[rel] = strings.Contains(string(src), "arch-test:raw-sql-reason")
		for _, lit := range sqlLiteralsIn(t, slash, src) {
			if _, ok := rawSQLInTestsAllowList[rel]; !ok {
				violations = append(violations, violation{file: rel, line: lit.line, hit: lit.hit})
			}
			seen[rel]++
		}
	})

	var stale []string
	for file, want := range rawSQLInTestsAllowList {
		switch got := seen[file]; {
		case got == 0:
			stale = append(stale, fmt.Sprintf("%s — listed with %d literal(s), holds none: remove the entry", file, want))
		case got != want:
			stale = append(stale, fmt.Sprintf("%s — listed with %d literal(s), holds %d: a raw-SQL site was %s", file, want, got, map[bool]string{true: "removed (lower the count)", false: "added (use typed SQL)"}[got < want]))
		}
		// A listed file owes the reader a reason in the file itself, next
		// to the SQL it is asking to keep — the ledger entry alone buries
		// it in a generated table.
		if !reasoned[file] {
			stale = append(stale, fmt.Sprintf("%s — allow-listed with no `// arch-test:raw-sql-reason — <why>` in the file: say why this SQL cannot be typed", file))
		}
	}
	slices.Sort(stale)
	for _, s := range stale {
		t.Errorf("rawSQLInTestsAllowList is out of step with the code — %s", s)
	}

	if len(violations) > 0 {
		t.Errorf("%d raw-SQL site(s) in test files — production canon (ADR 0004) applies to tests too; every DB access goes through sqlc-generated queries or a typed test-helper package. If the site is genuinely unavoidable, add the file to rawSQLInTestsAllowList with its literal count and say why in the relaxation comment:", len(violations))
		for _, v := range violations[:min0(len(violations), 25)] {
			t.Logf("  %s:%d — %s", v.file, v.line, v.hit[:min0(len(v.hit), 80)])
		}
		if len(violations) > 25 {
			t.Logf("  ... %d more", len(violations)-25)
		}
		// Ready-to-paste entries for the pair of counts, so the next
		// author does not have to rediscover them.
		byFile := map[string]int{}
		for rel, n := range seen {
			if _, listed := rawSQLInTestsAllowList[rel]; !listed {
				byFile[rel] = n
			}
		}
		files := make([]string, 0, len(byFile))
		for rel := range byFile {
			files = append(files, rel)
		}
		slices.Sort(files)
		for _, rel := range files {
			t.Logf("\t%q: %d,", rel, byFile[rel])
		}
	}
}

// isMigrationTest reports whether slash is a goose schema-migration test.
// There the raw SQL is the subject: the test applies the migration and then
// reads the catalogue, the constraints and the privileges it produced, which
// no generated query can express.
// isTestHelperPackage reports whether a non-test file is test support: its package name ends in
// `test` (identitytest, rlstest, pgtest, seedtest, a future crmtest). The rule is
// self-identifying on purpose — a list of directories would leave every package that is not on it
// outside the gate, which is how SQL moves out of a test file and out of sight.
func isTestHelperPackage(slash string, src []byte) bool {
	if isTestFile(slash) {
		return false
	}
	m := packageClauseRE.FindSubmatch(src)
	return len(m) == 2 && strings.HasSuffix(string(m[1]), "test")
}

var packageClauseRE = regexp.MustCompile(`(?m)^package\s+([A-Za-z_][A-Za-z0-9_]*)`)

func isMigrationTest(slash string) bool {
	base := filepath.Base(slash)
	return strings.Contains(base, "_migration") &&
		strings.HasSuffix(base, "_integration_test.go")
}

// rawSQLInTestsAllowList is the frozen inventory of test files that
// still hold raw SQL, path → the number of literals it holds. Every
// entry is a site that has not yet moved onto sqlc or a typed helper;
// the count is exact, so the list can only ever shrink.
// arch-relaxation: TestArch_NoRawSQLInTests | Test files that still seed through raw SQL, each with its literal count (ADR 0004; the 2026-05-25 SQL-leak finding). Asserted exactly: a file whose count grows fails, and a file whose count falls to zero must be removed.
var rawSQLInTestsAllowList = map[string]int{
	// cmd/api
	"cmd/api/account_recovery_matrix_e2e_test.go":    5,
	"cmd/api/approvals_e2e_test.go":                  1,
	"cmd/api/authority_attacks_adduser_e2e_test.go":  4,
	"cmd/api/batch_fill_e2e_test.go":                 3,
	"cmd/api/crm_follow_ups_e2e_test.go":             1,
	"cmd/api/crm_handover_e2e_test.go":               1,
	"cmd/api/crm_reschedule_e2e_test.go":             2,
	"cmd/api/dispatch_gate_e2e_test.go":              1,
	"cmd/api/dispatch_note_lead_e2e_test.go":         1,
	"cmd/api/dispatch_saga_e2e_test.go":              17,
	"cmd/api/distribution_e2e_test.go":               4,
	"cmd/api/home_perf_approvals_e2e_test.go":        3,
	"cmd/api/home_perf_e2e_test.go":                  16,
	"cmd/api/identity_contract_gaps_e2e_test.go":     1,
	"cmd/api/known_device_lock_order_e2e_test.go":    4,
	"cmd/api/late_event_replay_e2e_test.go":          2,
	"cmd/api/leaver_handover_wired_e2e_test.go":      7,
	"cmd/api/login_parity_e2e_test.go":               1,
	"cmd/api/marketplace_e2e_test.go":                1,
	"cmd/api/one_todo_e2e_test.go":                   3,
	"cmd/api/opening_receivables_bulk_e2e_test.go":   3,
	"cmd/api/order_pack_expiry_e2e_test.go":          3,
	"cmd/api/orders_credit_e2e_test.go":              3,
	"cmd/api/orders_flow_e2e_test.go":                2,
	"cmd/api/orders_import_credits_e2e_test.go":      12,
	"cmd/api/orders_reopen_e2e_test.go":              3,
	"cmd/api/orders_scope_e2e_test.go":               1,
	"cmd/api/platform_managed_names_e2e_test.go":     3,
	"cmd/api/purchase_credit_e2e_test.go":            2,
	"cmd/api/purchase_import_credits_e2e_test.go":    8,
	"cmd/api/purchase_saga_e2e_test.go":              3,
	"cmd/api/refresh_absolute_e2e_test.go":           1,
	"cmd/api/refresh_grace_client_e2e_test.go":       3,
	"cmd/api/retained_data_e2e_test.go":              1,
	"cmd/api/suspended_person_e2e_test.go":           1,
	"cmd/api/tenant_suspension_e2e_test.go":          5,
	"cmd/api/workbook_import_e2e_test.go":            1,
	"cmd/api/workbook_import_on_account_e2e_test.go": 1,
	"cmd/api/write_audit_e2e_test.go":                2,

	// cmd/bootstrap
	"cmd/bootstrap/seed_integration_test.go": 2,

	// cmd/mfa-keys
	"cmd/mfa-keys/reseal_integration_test.go": 2,

	// cmd/mfa-reset
	"cmd/mfa-reset/reset_integration_test.go": 1,

	// internal/common/jobs
	"internal/common/jobs/jobs_integration_test.go": 3,

	// internal/common/messaging
	"internal/common/messaging/dead_letter_replay_integration_test.go": 1,
	"internal/common/messaging/router_test.go":                         12,

	// internal/common/pg
	"internal/common/pg/join_scope_integration_test.go":           1,
	"internal/common/pg/migrations_roundtrip_integration_test.go": 1,

	// internal/crm/adapters
	"internal/crm/adapters/crm_lead_owner_integration_test.go":       2,
	"internal/crm/adapters/follow_up_scope_integration_test.go":      3,
	"internal/crm/adapters/home_reminders_integration_test.go":       5,
	"internal/crm/adapters/imported_customer_integration_test.go":    6,
	"internal/crm/adapters/imported_lead_integration_test.go":        2,
	"internal/crm/adapters/lead_batch_integration_test.go":           3,
	"internal/crm/adapters/lead_directory_integration_test.go":       7,
	"internal/crm/adapters/lead_handover_reads_integration_test.go":  6,
	"internal/crm/adapters/lead_list_filters_integration_test.go":    1,
	"internal/crm/adapters/lead_name_search_integration_test.go":     1,
	"internal/crm/adapters/lead_notes_integration_test.go":           3,
	"internal/crm/adapters/lead_owners_integration_test.go":          2,
	"internal/crm/adapters/lead_pool_source_integration_test.go":     5,
	"internal/crm/adapters/lead_projection_integration_test.go":      1,
	"internal/crm/adapters/lead_reads_integration_test.go":           5,
	"internal/crm/adapters/lead_sorts_integration_test.go":           1,
	"internal/crm/adapters/lead_walk_resume_integration_test.go":     4,
	"internal/crm/adapters/manual_lead_integration_test.go":          2,
	"internal/crm/adapters/reminder_due_scan_integration_test.go":    3,
	"internal/crm/adapters/reminder_history_fk_integration_test.go":  3,
	"internal/crm/adapters/reminder_mine_paging_integration_test.go": 3,
	"internal/crm/adapters/reminder_plans_integration_test.go":       18,
	"internal/crm/adapters/staff_stamp_integration_test.go":          1,

	// internal/dispatch/adapters
	"internal/dispatch/adapters/consignment_note_reader_integration_test.go": 5,
	"internal/dispatch/adapters/home_facts_integration_test.go":              4,

	// internal/documents/adapters
	"internal/documents/adapters/share_link_repository_pg_integration_test.go": 4,

	// internal/identity/adapters
	"internal/identity/adapters/audit_module_records_integration_test.go":        1,
	"internal/identity/adapters/audit_tenant_filter_integration_test.go":         7,
	"internal/identity/adapters/device_counts_integration_test.go":               4,
	"internal/identity/adapters/device_trust_integration_test.go":                5,
	"internal/identity/adapters/email_change_request_repository_pg_test.go":      2,
	"internal/identity/adapters/home_facts_integration_test.go":                  4,
	"internal/identity/adapters/identity_readers_integration_test.go":            1,
	"internal/identity/adapters/lockout_atomic_integration_test.go":              2,
	"internal/identity/adapters/member_handover_latest_integration_test.go":      6,
	"internal/identity/adapters/membership_repository_pg_test.go":                2,
	"internal/identity/adapters/mfa_repository_pg_integration_test.go":           1,
	"internal/identity/adapters/permission_request_oldest_integration_test.go":   12,
	"internal/identity/adapters/permission_request_scope_integration_test.go":    1,
	"internal/identity/adapters/person_guard_one_connection_integration_test.go": 1,
	"internal/identity/adapters/preference_pg_integration_test.go":               1,
	"internal/identity/adapters/refresh_token_repository_pg_test.go":             1,
	"internal/identity/adapters/reporting_tree_pg_integration_test.go":           12,
	"internal/identity/adapters/role_hierarchy_edges_pg_test.go":                 3,
	"internal/identity/adapters/role_holders_integration_test.go":                11,
	"internal/identity/adapters/role_repository_pg_test.go":                      2,
	"internal/identity/adapters/round12_integration_test.go":                     2,
	"internal/identity/adapters/saved_views_integration_test.go":                 2,

	// internal/identity/app
	"internal/identity/app/command/flow_integration_test.go":       2,
	"internal/identity/app/command/login_race_integration_test.go": 1,

	// internal/identity/ports
	"internal/identity/ports/authn/write_audit_test.go": 1,

	// internal/inventory/adapters
	"internal/inventory/adapters/home_facts_integration_test.go":                  5,
	"internal/inventory/adapters/product_prices_integration_test.go":              8,
	"internal/inventory/adapters/stock_facts_integration_test.go":                 1,
	"internal/inventory/adapters/stock_movement_author_check_integration_test.go": 1,
	"internal/inventory/adapters/surviving_protections_integration_test.go":       1,

	// internal/orders/adapters
	"internal/orders/adapters/batch_allocations_integration_test.go":      4,
	"internal/orders/adapters/credit_applications_integration_test.go":    17,
	"internal/orders/adapters/customer_accounts_integration_test.go":      21,
	"internal/orders/adapters/deposit_slips_integration_test.go":          4,
	"internal/orders/adapters/dispatch_requests_rls_integration_test.go":  3,
	"internal/orders/adapters/home_cheques_integration_test.go":           9,
	"internal/orders/adapters/home_facts_integration_test.go":             12,
	"internal/orders/adapters/import_credits_integration_test.go":         8,
	"internal/orders/adapters/money_lock_integration_test.go":             11,
	"internal/orders/adapters/order_numbers_integration_test.go":          4,
	"internal/orders/adapters/order_sorts_integration_test.go":            1,
	"internal/orders/adapters/payments_fk_integration_test.go":            1,
	"internal/orders/adapters/receipt_author_check_integration_test.go":   1,
	"internal/orders/adapters/receipt_cancel_integration_test.go":         10,
	"internal/orders/adapters/receipt_scope_strategy_integration_test.go": 8,
	"internal/orders/adapters/receipt_search_scope_integration_test.go":   3,
	"internal/orders/adapters/receipt_snapshot_integration_test.go":       1,
	"internal/orders/adapters/receipt_wide_scope_integration_test.go":     3,
	"internal/orders/adapters/receipts_integration_test.go":               4,
	"internal/orders/adapters/receivable_scan_integration_test.go":        5,
	"internal/orders/adapters/receivables_store_integration_test.go":      7,
	"internal/orders/adapters/token_saga_integration_test.go":             1,

	// internal/platform/adapters
	"internal/platform/adapters/contact_upload_integration_test.go":                 1,
	"internal/platform/adapters/explain_seed_integration_test.go":                   2,
	"internal/platform/adapters/lead_account_repository_pg_integration_test.go":     1,
	"internal/platform/adapters/platform_lead_listing_integration_test.go":          3,
	"internal/platform/adapters/unverified_contact_paging_integration_test.go":      15,
	"internal/platform/adapters/unverified_contact_scan_budget_integration_test.go": 2,
	"internal/platform/adapters/unverified_contact_walk_gate_integration_test.go":   8,

	// internal/purchase/adapters
	"internal/purchase/adapters/credit_applications_integration_test.go":    5,
	"internal/purchase/adapters/due_scan_jobwork_integration_test.go":       4,
	"internal/purchase/adapters/import_credits_integration_test.go":         3,
	"internal/purchase/adapters/payment_author_check_integration_test.go":   1,
	"internal/purchase/adapters/payment_search_scope_integration_test.go":   2,
	"internal/purchase/adapters/statement_business_day_integration_test.go": 1,

	// internal/tasks/adapters
	"internal/tasks/adapters/work_item_walk_integration_test.go": 5,

	// Test-helper packages — the sanctioned home for fixture SQL. These
	// are counted like every other site, so moving SQL out of a test file
	// and into a helper is visible in this ledger rather than a way to
	// leave the gate behind. What each holds is administration and
	// introspection (catalog reads, DDL for the harness, session GUCs,
	// advisory locks) or a fixture a generated query cannot write.
	"cmd/bootstrap/seedtest/seedtest.go":                  15,
	"internal/common/audit/audittest/audittest.go":        2,
	"internal/common/messaging/messagingtest/inbox.go":    1,
	"internal/common/messaging/messagingtest/outbox.go":   7,
	"internal/common/messaging/messagingtest/written.go":  2,
	"internal/common/pg/rlstest/rlstest.go":               3,
	"internal/common/pgtest/container.go":                 3,
	"internal/common/pgtest/explain_test.go":              15,
	"internal/common/pgtest/export_test.go":               1,
	"internal/common/pgtest/giveback.go":                  1,
	"internal/common/pgtest/keyprobe.go":                  1,
	"internal/common/pgtest/pool_integration_test.go":     2,
	"internal/common/pgtest/reads.go":                     3,
	"internal/common/pgtest/server.go":                    4,
	"internal/common/pgtest/server_integration_test.go":   6,
	"internal/common/pgtest/shared_integration_test.go":   8,
	"internal/common/pgtest/sortgate.go":                  1,
	"internal/common/pgtest/sortgate_integration_test.go": 21,
	"internal/common/pgtest/stats.go":                     3,
	"internal/common/pgtest/tail.go":                      5,
	"internal/common/pgtest/tail_integration_test.go":     8,
	"internal/common/pgtest/template.go":                  4,
	"internal/identity/identitytest/identitytest.go":      8,
}

// rawSQLKeywordRE matches the statement shapes that have no place in a
// test file. Deliberately TIGHT: an UPPERCASE keyword followed by the
// syntax that makes it a statement, so an email address, a test name
// holding the word "Update", or a Go identifier never matches.
//
// DML and DDL both count. The DDL half was missing until 2026-12-20,
// which let the tests that install a trigger or a guard function as the
// database owner — the "prove the route is refused" shape — carry raw
// SQL without ever being listed. EXPLAIN is still absent on purpose:
// those gates are allow-listed by file suffix.
var rawSQLKeywordRE = regexp.MustCompile(`\b(` +
	// DML
	`SELECT\s+(?:count\(|[a-z_*]|DISTINCT|set_config)` +
	`|INSERT\s+INTO\b|UPDATE\s+[a-z_]+\s+SET\b|DELETE\s+FROM\b` +
	// DDL and session setup
	`|CREATE\s+(?:OR\s+REPLACE\s+)?(?:TEMP(?:ORARY)?\s+)?(?:TABLE|TRIGGER|FUNCTION|PROCEDURE|INDEX|SCHEMA|VIEW|TYPE|EXTENSION|POLICY|RULE|SEQUENCE)\b` +
	`|ALTER\s+(?:TABLE|INDEX|SCHEMA|TYPE|POLICY|SEQUENCE)\b` +
	`|DROP\s+(?:TABLE|TRIGGER|FUNCTION|PROCEDURE|INDEX|SCHEMA|VIEW|TYPE|POLICY|RULE|SEQUENCE)\b` +
	`|TRUNCATE\s+[a-z_]|GRANT\s+[a-z_]|REVOKE\s+[a-z_]` +
	`|SET\s+(?:LOCAL\s+)?(?:search_path|session\s+authorization|role|constraints)\b` +
	`|DO\s+\$)`)

// sqlStringLiteral is one string literal whose contents read as SQL.
type sqlStringLiteral struct {
	line int
	hit  string
}

// sqlLiteralsIn reports the string literals of src that match
// rawSQLKeywordRE, in source order, each at the line its opening quote
// sits on.
//
// The AST decides what counts as a string literal, so a raw literal
// opened on one line and continued on the next is seen exactly like a
// single-line one — the line-scanning filter this replaced inspected
// only lines that held a quote character, which let the multi-line
// shape through untouched (seedCrmLead was invisible to it). Comments
// are not literals, so no comment stripping is needed either.
func sqlLiteralsIn(t *testing.T, path string, src []byte) []sqlStringLiteral {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Errorf("parse %s: %v", path, err)
		return nil
	}
	var out []sqlStringLiteral
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		if rawSQLKeywordRE.MatchString(value) {
			out = append(out, sqlStringLiteral{
				line: fset.Position(lit.Pos()).Line,
				hit:  strings.TrimSpace(value),
			})
		}
		return true
	})
	return out
}

// ----------------------------------------------------------------------------
// TP2: TestArch_TestsWrapErrorsWithPercentW
// ----------------------------------------------------------------------------
//
// Sister to TestArch_ErrorWrappingUsesPercentW (production-only).
// Tests use fmt.Errorf to construct test-fixture errors too —
// %v / %s loses errors.Is/As chain just like in production.
//
// Allow-list: t.Errorf / t.Fatalf / t.Logf format strings (those
// are test framework output, not wrapped errors).
func TestArch_TestsWrapErrorsWithPercentW(t *testing.T) {
	t.Parallel()

	type violation struct {
		file string
		line int
	}
	var violations []violation

	walkGoFiles(t, repoRoot(t), true, func(path string, src []byte) {
		slash := pathToSlash(path)
		if !isTestFile(slash) || archTestFile(slash) {
			return
		}
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, name := callPkgAndName(call.Fun)
			if pkg != "fmt" || name != "Errorf" {
				return true
			}
			if len(call.Args) < 2 {
				return true
			}
			fmtLit, ok := call.Args[0].(*ast.BasicLit)
			if !ok {
				return true
			}
			format := fmtLit.Value
			if !strings.Contains(format, "%v") && !strings.Contains(format, "%s") {
				return true
			}
			lastArg := call.Args[len(call.Args)-1]
			lastText := exprText(lastArg)
			if !strings.Contains(strings.ToLower(lastText), "err") {
				return true
			}
			if strings.Contains(format, "%w") {
				return true
			}
			violations = append(violations, violation{
				file: slash, line: fset.Position(call.Pos()).Line,
			})
			return true
		})
	})

	if len(violations) > 0 {
		t.Errorf("%d test-file fmt.Errorf call(s) wrap error with %%v/%%s — use %%w to preserve errors.Is/As chain (Russ Cox 'Working with Errors in Go 1.13'). Sister rule to TestArch_ErrorWrappingUsesPercentW (production):", len(violations))
		for _, v := range violations[:min0(len(violations), 25)] {
			t.Logf("  %s:%d", v.file, v.line)
		}
	}
}

// ----------------------------------------------------------------------------
// TP3: TestArch_NoSensitiveKeysInTestLogs
// ----------------------------------------------------------------------------
//
// Sister to TestArch_NoSensitiveFieldsInLogArgs (production-only).
// Tests that pass `password` / `secret` / `api_key` / `private_key`
// as slog field keys risk credential leakage if the test logger
// writes to stdout/CI logs.
//
// Excludes `token` + `jwt` (LeadKart legitimately logs token METADATA
// like token_id, jwt_kid; same exclusion as the production rule).
func TestArch_NoSensitiveKeysInTestLogs(t *testing.T) {
	t.Parallel()

	sensitiveRE := regexp.MustCompile(`(?i)(password|secret|api_key|private_key)`)

	type violation struct {
		file string
		line int
		key  string
	}
	var violations []violation

	walkGoFiles(t, repoRoot(t), true, func(path string, src []byte) {
		slash := pathToSlash(path)
		if !isTestFile(slash) || archTestFile(slash) {
			return
		}
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, _ := callPkgAndName(call.Fun)
			if pkg != "slog" {
				return true
			}
			for _, arg := range call.Args {
				lit, ok := arg.(*ast.BasicLit)
				if !ok {
					continue
				}
				if !sensitiveRE.MatchString(lit.Value) {
					continue
				}
				violations = append(violations, violation{
					file: slash, line: fset.Position(lit.Pos()).Line, key: lit.Value,
				})
			}
			return true
		})
	})

	if len(violations) > 0 {
		t.Errorf("%d test-file slog call(s) pass sensitive key (password/secret/api_key/private_key) — same canon as TestArch_NoSensitiveFieldsInLogArgs (production):", len(violations))
		for _, v := range violations[:min0(len(violations), 25)] {
			t.Logf("  %s:%d — %s", v.file, v.line, v.key)
		}
	}
}

// ----------------------------------------------------------------------------
// TP4: TestArch_NoStringInterpInTestSQLConstruction
// ----------------------------------------------------------------------------
//
// Sister to TestArch_NoStringInterpInSQLConstruction (production-only).
// fmt.Sprintf("SELECT ... %s", x) for SQL construction is a SQL
// injection vector + bypasses pgx parameter binding. Same anti-
// pattern in tests.
//
// NO ALLOW-LIST. The 2026-05-29 outbox-helper finding (ADR 0062
// Amendment 1) proved the previous helper-package allow-list was a
// loophole: messagingtest/outboxtest.go used
// `fmt.Sprintf(`+"`"+`SELECT ... %s.outbox ...`+"`"+`, schema)` to
// switch schema names — exactly the construction this rule names — yet
// was allow-listed AND used a BACKTICK literal the old double-quote-only
// regex never matched. Both holes are closed here: the matcher now
// covers backtick literals too, and the allow-list is gone. Every test
// helper uses a static `const q` parameterised query instead
// (identitytest / audittest / rlstest / seedtest / inboxtest are the
// canonical shape). Schema/table-name switching, when genuinely needed,
// belongs in a per-schema typed helper, not a Sprintf'd format string.
func TestArch_NoStringInterpInTestSQLConstruction(t *testing.T) {
	t.Parallel()

	sqlKw := regexp.MustCompile(`(?i)\b(SELECT|INSERT|UPDATE|DELETE|WHERE|FROM|JOIN|UNION)\b`)
	// Match fmt.Sprintf with EITHER a double-quoted or a backtick
	// (raw-string) first argument. The backtick form is the one the
	// outboxtest.go anti-pattern used; the old double-quote-only regex
	// missed it entirely.
	sprintfDQ := regexp.MustCompile(`(?i)fmt\.Sprintf\(\s*"([^"]*)"`)
	sprintfBT := regexp.MustCompile("(?i)fmt\\.Sprintf\\(\\s*`([^`]*)`")

	type violation struct {
		file string
		line int
	}
	var violations []violation

	walkGoFiles(t, repoRoot(t), true, func(path string, src []byte) {
		slash := pathToSlash(path)
		// Scope: test files + the test-helper package source files
		// (audittest.go etc. are not *_test.go but ARE test infra). The
		// pgtest container provisioner is excluded — its only Sprintf is
		// a GRANT DDL where role/schema names are unparameterizable, and
		// it lives in pgtest/ (not a typed read helper).
		isHelperSrc := strings.HasSuffix(slash, "/audittest.go") ||
			strings.HasSuffix(slash, "/inboxtest.go") ||
			strings.HasSuffix(slash, "/rlstest.go") ||
			strings.HasSuffix(slash, "/seedtest.go") ||
			strings.HasSuffix(slash, "/identitytest.go")
		if (!isTestFile(slash) && !isHelperSrc) || archTestFile(slash) {
			return
		}
		text := string(src)
		for i, ln := range strings.Split(text, "\n") {
			for _, re := range []*regexp.Regexp{sprintfDQ, sprintfBT} {
				m := re.FindStringSubmatch(ln)
				if m == nil {
					continue
				}
				if sqlKw.MatchString(m[1]) {
					violations = append(violations, violation{file: slash, line: i + 1})
				}
			}
		}
	})

	if len(violations) > 0 {
		t.Errorf("%d test/helper fmt.Sprintf(\"SELECT/INSERT/... %%s\") call(s) building SQL — use a static `const q` parameterised query in a typed helper (see identitytest/audittest). NO allow-list since the 2026-05-29 outbox-helper finding. Sister rule to TestArch_NoStringInterpInSQLConstruction (production):", len(violations))
		for _, v := range violations[:min0(len(violations), 25)] {
			t.Logf("  %s:%d", v.file, v.line)
		}
	}
}

// ----------------------------------------------------------------------------
// TPMeta: TestMeta_ProductionOnlyRulesAreJustified
// ----------------------------------------------------------------------------
//
// **The institutional fix.** Every arch-test that scopes itself
// production-only (`walkGoFiles(..., includeTests=false, ...)`) MUST
// carry a godoc justification saying WHY tests are excluded. Catches
// future blind-spots at PR time — drift becomes impossible because
// the next reviewer sees the missing rationale.
//
// Acceptable godoc markers (case-insensitive substring match in the
// docblock immediately preceding the function declaration):
//   - `Scope: production` — production-only rule (e.g. domain
//     constructor patterns don't apply to test helpers)
//   - `arch-test:production-only — <reason>` — explicit marker
//   - `tests-covered-by:` — references the TD/TP test that covers
//     the test-side equivalent
//
// This is the META gate that prevents the SQL-leak class of
// findings from recurring on OTHER rules. Every rule must declare
// scope intent — silent test-blindness is forbidden going forward.
func TestMeta_ProductionOnlyRulesAreJustified(t *testing.T) {
	t.Parallel()

	archDir := filepath.Join(internalDir(t), "architecture")

	type violation struct {
		file string
		fn   string
		line int
	}
	var violations []violation

	walkGoFiles(t, archDir, true, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		body := string(src)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if !strings.HasPrefix(name, "TestArch_") && !strings.HasPrefix(name, "TestMeta_") {
				continue
			}
			// Scan the function BODY only (not the gap between this
			// func's body close and the next func's docblock) for a
			// walkGoFiles call with the literal `false` argument as
			// the third positional. Use AST.
			callsProdOnly := false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				ident, ok := call.Fun.(*ast.Ident)
				if !ok || ident.Name != "walkGoFiles" {
					return true
				}
				if len(call.Args) < 3 {
					return true
				}
				lit, ok := call.Args[2].(*ast.Ident)
				if !ok || lit.Name != "false" {
					return true
				}
				callsProdOnly = true
				return false
			})
			if !callsProdOnly {
				continue
			}
			// Godoc precedes the func decl. Look at the 1000-char
			// window before the decl start for the scope marker.
			start := int(fd.Pos()) - 1
			docStart := start - 1000
			if docStart < 0 {
				docStart = 0
			}
			doc := strings.ToLower(body[docStart:start])
			if strings.Contains(doc, "scope: production") ||
				strings.Contains(doc, "arch-test:production-only") ||
				strings.Contains(doc, "tests-covered-by:") {
				continue
			}
			violations = append(violations, violation{
				file: pathToSlash(path), fn: name, line: fset.Position(fd.Pos()).Line,
			})
		}
	})

	if len(violations) > 0 {
		t.Errorf("%d arch-test(s) call walkGoFiles(..., includeTests=false, ...) without a scope marker — every production-only rule MUST justify why tests are excluded. Add one of: `// Scope: production — <reason>` OR `arch-test:production-only — <reason>` OR `tests-covered-by: TestArch_<TD>` to the function godoc. Prevents the recurrence of the 2026-05-25 SQL-leak gap (test-side blindness):", len(violations))
		for _, v := range violations[:min0(len(violations), 25)] {
			t.Logf("  %s:%d — %s", v.file, v.line, v.fn)
		}
		if len(violations) > 25 {
			t.Logf("  ... %d more", len(violations)-25)
		}
	}
}
