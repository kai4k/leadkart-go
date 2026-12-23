// outbox_arch_test.go — fitness function gating the "Transactional
// Outbox with Monotonic Ordering" canon per ADR 0027 + Brandur Leach
// "There's always an events table" + Chris Richardson Microservices
// Patterns ch.3.
//
// THE INVARIANT — every SELECT against any `<schema>.outbox` table
// that has an `ORDER BY` clause MUST include `id` as a tiebreaker.
//
// THE BUG THE TEST PREVENTS — when two events commit with the same
// `created_at` (or `occurred_at`) timestamp, Postgres returns them in
// undefined order on the tie. For a state-machine event sequence
// (e.g. `TenantRegistered` immediately followed by `TenantActivated`
// inside the same tx), the consumer can receive Activated BEFORE
// Registered → downstream state machine breaks. UUIDv7 `id` is
// time-monotonic + provides the required tiebreaker.
//
// SOURCES (the FAANG canon this test enforces):
//   - Brandur Leach "Transactionally Staged Job Drains in Postgres"
//     — drain loop orders by `id`.
//   - Apache Kafka — strict per-partition ordering via offset; the
//     LeadKart equivalent is `id` within a tenant.
//   - Stripe Events API — monotonic `id` per integration; consumers
//     paginate by id.
//   - ThreeDotsLabs Watermill SQL outbox — dispatcher orders by `id`.
//   - Chris Richardson *Microservices Patterns* ch.3 — names the
//     monotonic-id requirement explicitly.
//   - AWS Kinesis Data Streams — SequenceNumber per shard.
//
// arch-test:no-synctest — purely-static analysis test; no goroutines,
// no time-bound, no DB.

package architecture_test

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// orderByOutboxRE captures lines that start an ORDER BY clause in
// a query against a *.outbox table. The matcher is per-line because
// sqlc-formatted queries put ORDER BY on its own line. The earlier
// part of the same query MUST mention `outbox` (case-insensitive)
// so the heuristic doesn't fire on unrelated SELECTs.
//
// Terminators (any one stops the capture):
//   - semicolon (`;`)
//   - newline (`\n`) — handles both .sql files (one-clause-per-line)
//     AND Go raw-string SQL literals (the string literal is on ONE
//     source line, so the newline after the literal terminates).
//   - backtick (“ ` “) — the Go raw-string terminator; without
//     this, an inline SQL literal like
//     `SELECT ... ORDER BY x, id`, schema)`
//     would capture past the closing backtick + into the Go code.
//   - whitespace + LIMIT/FOR/FETCH — standard SQL clause boundaries.
//
// Non-raw string used because Go raw strings can't contain a backtick.
var orderByOutboxRE = regexp.MustCompile("(?i)ORDER\\s+BY\\s+([^;\\n`]+?)(?:\\s+(?:LIMIT|FOR|FETCH)\\b|[;\\n`]|$)")

// outboxTableRE matches `<schema>.outbox` references — used to scope
// the gate to outbox queries specifically (don't flag ORDER BYs on
// other tables).
var outboxTableRE = regexp.MustCompile(`(?i)\b\w+\.outbox\b`)

// TestArch_OutboxSelectsOrderByMonotonicTiebreaker walks every SQL
// source file (the hand-written .sql files sqlc reads, plus the
// generated .sql.go embedded query strings) and asserts that any ORDER
// BY clause targeting a `*.outbox` table ends with `id` (or `id DESC`)
// as a tiebreaker. Per ADR 0027 + the citations in the file header.
//
// NOTE: as of ADR 0062 Amendment 1 (strict-TDL subscriber-based outbox
// testing) there are NO test helpers that read the outbox table — tests
// observe emissions on the Watermill bus via the production forwarder.
// So this gate now scopes to PRODUCTION SQL only.
func TestArch_OutboxSelectsOrderByMonotonicTiebreaker(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_OutboxSelectsOrderByMonotonicTiebreaker", checkOutboxSelectsOrderBy)
}

func checkOutboxSelectsOrderBy(t *testing.T, root, ext string) []finding {
	t.Helper()

	var out []finding
	examined, clauses := 0, 0

	candidates := collectOutboxQueryFiles(t, root, ext)

	for _, path := range candidates {
		src, err := os.ReadFile(path) //nolint:gosec // arch-test fixture path under internal/
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		body := string(src)

		// Quick filter: file must touch an outbox table at all.
		if !outboxTableRE.MatchString(body) {
			continue
		}
		examined++

		// Find every ORDER BY clause + check its column list ends
		// with `id` (or includes id as a tiebreaker).
		matches := orderByOutboxRE.FindAllStringSubmatchIndex(body, -1)
		for _, m := range matches {
			start, end := m[2], m[3]
			clause := strings.TrimSpace(body[start:end])

			// Heuristic: only count this match if the SURROUNDING
			// query mentions outbox. Look back ~500 chars from the
			// ORDER BY to find FROM <schema>.outbox.
			lbStart := start - 500
			if lbStart < 0 {
				lbStart = 0
			}
			lookback := body[lbStart:start]
			// Stay inside this query: a previous statement's outbox mention is not ours.
			if i := strings.LastIndex(lookback, ";"); i >= 0 {
				lookback = lookback[i:]
			}
			if !outboxTableRE.MatchString(lookback) {
				continue
			}

			clauses++
			if !clauseHasIDTiebreaker(clause) {
				out = append(out, finding{outboxRel(root, path) + ":" + clause, "ORDER BY " + clause + " — missing `id` tiebreaker (ties produce undefined order)"})
			}
		}
	}

	return append(out, outboxScanFloor(ext, examined, clauses)...)
}

// liveOutboxFileFloor is the least number of files naming `<schema>.outbox` the live tree holds
// (messaging, obs backlog, testsupport SQL...): fewer means the walk lost its inputs.
const liveOutboxFileFloor = 3

// outboxScanFloor fails a scan that saw too few outbox files, or (live only) no ORDER BY clause
// on the outbox at all: a gate that examined nothing proves nothing.
func outboxScanFloor(ext string, files, clauses int) []finding {
	live := ext == ".go"
	floor := 1
	if live {
		floor = liveOutboxFileFloor
	}
	var out []finding
	if files < floor {
		out = vacuous(0, "outbox-referencing file")
	}
	if live && clauses == 0 {
		out = append(out, vacuous(0, "outbox ORDER BY clause")...)
	}
	return out
}

// collectOutboxQueryFiles returns every non-test SQL or Go source under internal/ (but not this
// package) that may hold an outbox query: the outbox is the shared common.outbox, so its
// queries live in common/, obs/ and testsupport/, not in a per-module outbox.sql.
func collectOutboxQueryFiles(t *testing.T, root, ext string) []string {
	t.Helper()

	var paths []string
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "architecture" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if strings.HasSuffix(name, ".sql") || (strings.HasSuffix(name, ext) && !strings.HasSuffix(name, "_test"+ext)) {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal: %v", err)
	}
	return paths
}

// outboxRel is path as the stable repo-relative slash key.
func outboxRel(root, path string) string {
	r, err := filepath.Rel(root, path)
	if err != nil {
		return pathToSlash(path)
	}
	return pathToSlash(r)
}

// clauseHasIDTiebreaker reports whether the supplied ORDER BY column
// list ends in (or includes as a tiebreaker) `id`. Accepts:
//
//	"created_at, id"               -- canonical
//	"created_at ASC, id ASC"       -- explicit direction
//	"occurred_at DESC, id DESC"    -- DESC tail
//	"id"                           -- id-only (Watermill canon)
//
// Rejects:
//
//	"created_at"                   -- THE BUG
//	"occurred_at DESC"             -- THE BUG (history query)
//	"created_at, topic"            -- has a tiebreaker but not `id`
func clauseHasIDTiebreaker(clause string) bool {
	// Split on commas — last segment is the strongest tiebreaker.
	parts := strings.Split(clause, ",")
	last := strings.TrimSpace(parts[len(parts)-1])
	// Strip trailing direction marker + any trailing punctuation.
	last = strings.TrimSuffix(last, ";")
	last = strings.TrimSpace(last)
	tokens := strings.Fields(last)
	if len(tokens) == 0 {
		return false
	}
	col := strings.ToLower(tokens[0])
	// "offset" is common.outbox's own monotonic bigserial key (watermill-sql queue schema).
	return col == "id" || col == `"offset"`
}

// TestArch_OutboxDrainUsesSkipLocked asserts every outbox drain query
// (the forwarder's "unforwarded" SELECT) carries FOR UPDATE SKIP LOCKED.
// Without it, two forwarder replicas (e.g. during a rolling deploy) read
// the same rows and both publish — duplicate downstream delivery. Brandur
// Leach "Transactionally Staged Job Drains" + Watermill SQL outbox +
// river-queue all use SKIP LOCKED for exactly this.
//
// The drain query is identified as the SELECT against <schema>.outbox
// whose predicate filters unforwarded rows (NOT forwarded / forwarded =
// false). The InsertX and MarkXForwarded statements are not drains and
// are not checked.
//
// arch-test:no-synctest — purely-static analysis test.
func TestArch_OutboxDrainUsesSkipLocked(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_OutboxDrainUsesSkipLocked", checkOutboxDrainUsesSkipLocked)
}

func checkOutboxDrainUsesSkipLocked(t *testing.T, root, ext string) []finding {
	t.Helper()

	// A drain SELECT: references <schema>.outbox AND filters unforwarded
	// rows. Match the query body between a `-- name:` header and the next
	// header (or EOF) so we test each named query independently.
	unforwardedRE := regexp.MustCompile(`(?i)\b(not\s+(?:forwarded|acked)|(?:forwarded|acked)\s*=\s*false)\b`)
	aggregateRE := regexp.MustCompile(`(?i)\b(?:min|max|count)\s*\(`) // a metrics read, not a drain
	skipLockedRE := regexp.MustCompile(`(?i)for\s+update\s+skip\s+locked`)
	nameSplitRE := regexp.MustCompile(`(?m)^--\s*name:`)

	var out []finding
	examined := 0
	candidates := collectOutboxQueryFiles(t, root, ext)
	for _, path := range candidates {
		src, err := os.ReadFile(path) //nolint:gosec // arch-test fixture path under internal/
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		body := string(src)
		if !outboxTableRE.MatchString(body) {
			continue
		}
		examined++
		// Split into per-query blocks so a SKIP LOCKED on one query can't
		// satisfy a different unguarded drain in the same file.
		for _, block := range nameSplitRE.Split(body, -1) {
			if !outboxTableRE.MatchString(block) || !unforwardedRE.MatchString(block) || aggregateRE.MatchString(block) {
				continue
			}
			// This block is a drain SELECT. It must lock-and-skip.
			if !skipLockedRE.MatchString(block) {
				out = append(out, finding{outboxRel(root, path), "outbox drain query lacks FOR UPDATE SKIP LOCKED — concurrent forwarders double-publish"})
			}
		}
	}

	// The live drain is the watermill-sql subscriber (its SELECT carries FOR UPDATE SKIP LOCKED):
	// pin that the forwarder still uses it over the shared schema, and that the scan saw its inputs.
	out = append(out, outboxScanFloor(ext, examined, 1)...)
	if ext == ".go" {
		const fwdPath = "internal/common/messaging/outbox_forwarder.go"
		fwd, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(fwdPath))) //nolint:gosec // arch-test path under internal/
		switch {
		case err != nil:
			out = append(out, finding{fwdPath, "outbox forwarder source unreadable: " + err.Error()})
		case !strings.Contains(string(fwd), "wmsql.NewSubscriber") || !strings.Contains(string(fwd), "OutboxQueueSchema"):
			out = append(out, finding{fwdPath, "the outbox drain is no longer the watermill-sql subscriber over OutboxQueueSchema (SKIP LOCKED is its guarantee)"})
		}
	}
	return out
}

// sqlReadsOutboxRE matches a SQL string literal that READS the outbox
// table — a `FROM`/`JOIN`/`INTO`/`UPDATE` clause naming `<schema>.outbox`.
// Restricted to a SQL verb prefix so prose mentioning "writes a row to
// crm.outbox" inside Go comments / non-SQL string args doesn't trip the
// gate (and the AST walk only inspects STRING literals anyway, never
// comments).
var sqlReadsOutboxRE = regexp.MustCompile(`(?i)\b(?:from|join|into|update)\s+\w+\.outbox\b`)

// TestArch_NoDirectOutboxStateAssertions forbids ANY test or test-helper
// file from reading an `<schema>.outbox` table in SQL. Per ADR 0062
// Amendment 1 (strict-TDL subscriber-based outbox testing): outbox
// emissions are observed on the Watermill bus via the production
// OutboxForwarder + an in-process subscriber — NEVER by SELECTing the
// outbox table.
//
// WHY THIS GATE EXISTS — TestArch_NoRawSQLInTests (TP1) bans raw SQL in
// *_test.go files but EXPLICITLY ALLOW-LISTS the typed-helper packages
// (audittest, messagingtest, rlstest, seedtest, identitytest). The
// deleted messagingtest/outboxtest.go lived inside that allow-list, so
// TP1 could never have caught it. This gate closes the gap: it scans the
// helper packages TOO, with a rule narrow enough (outbox-table reads
// only) that it doesn't duplicate TP1.
//
// SCOPE — test files + the `*test/` helper-package source files. NOT
// production (`internal/<mod>/adapters/sql/*.sql` + `adapters/db/*.sql.go`
// legitimately read the outbox; the forwarder is the production drain).
//
// arch-test:no-synctest — purely-static analysis test.
func TestArch_NoDirectOutboxStateAssertions(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoDirectOutboxStateAssertions", checkNoDirectOutboxStateAssertions)
}

func checkNoDirectOutboxStateAssertions(t *testing.T, root, ext string) []finding {
	t.Helper()

	var out []finding
	examined := 0

	for _, top := range []string{"internal", "cmd"} {
		walkSources(t, root, top, ext, true, func(rel string, src []byte) {
			slash := rel
			// Only test files + test-helper package source files are in scope.
			isHelperPkg := strings.Contains(slash, "/audittest/") ||
				strings.Contains(slash, "/messagingtest/") ||
				strings.Contains(slash, "/rlstest/") ||
				strings.Contains(slash, "/seedtest/") ||
				strings.Contains(slash, "/identitytest/")
			if !isTestFile(slash) && !isHelperPkg {
				return
			}
			// The arch package's own files (this very test) mention the regex
			// pattern + table name in source — skip to avoid self-matching the
			// raw pattern. The matcher scans STRING literals; this file's
			// pattern is a regexp literal, not a SQL read, but skip anyway for
			// clarity.
			if archTestFile(slash) {
				return
			}

			examined++
			_, f := parseFile(t, rel, src)
			ast.Inspect(f, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				if sqlReadsOutboxRE.MatchString(lit.Value) {
					out = append(out, finding{slash + ":" + strings.TrimSpace(lit.Value), "outbox-table read in test/helper code — observe emissions via the forwarder + subscriber (ADR 0062 Amendment 1)"})
				}
				return true
			})
		})
	}

	return append(out, vacuous(examined, "test or helper file")...)
}
