// orders_arch_test.go — Orders module fitness functions per ADR 0063 §"Fitness function".
//
// ADR 0063 declares two mechanical assertions specific to the Orders
// module that ride alongside the generic principle-tests (Layer 1).
// Both are catalog-named (`TestArch_Orders*`) so [TestMeta_EveryAcceptedADRHasFitnessFunctionRef]
// resolves the ADR's references.
//
// Tests in this file:
//   - TestArch_OrdersAggregatesDoNotImportPgx       (ADR 0063 fitness #1)
//   - TestArch_OrdersInvoiceNumberHasGaplessAllocation (ADR 0063 fitness #2)
//
// The second test pins the gapless-allocation SQL
// (`internal/orders/adapters/sql/invoice_number_sequences.sql`) to a
// row-UPDATE-RETURNING shape and bans `nextval()` on a Postgres SEQUENCE
// (which would burn numbers on tx rollback → gaps → GSTR-1 audit fail).
//
//nolint:dupword,revive // arch tests intentionally have catalog-style headers

package architecture_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ----------------------------------------------------------------------------
// TestArch_OrdersAggregatesDoNotImportPgx
// ----------------------------------------------------------------------------
//
// `internal/orders/domain/**` (every aggregate package) MUST NOT import:
//   - github.com/jackc/pgx/v5
//   - github.com/jackc/pgx/v5/pgxpool
//   - github.com/jackc/pgx/v5/pgtype
//   - internal/orders/adapters/db (the sqlc-generated package)
//
// Per ADR 0047 layer-boundary discipline + ADR 0063 §1: the Orders
// domain layer is pure Go + identity-domain imports; the driver
// vocabulary belongs in adapters/.
//
// Complements the generic [TestArch_NoDBTypesInDomainSignatures] —
// that one catches pgx-typed signatures across all modules; this one
// catches Orders-specific imports including the sqlc-generated
// adapters/db carve-out.
//
// Scope: production — domain layer imports are a production-only
// concern. Test files under orders/domain are allowed to import
// fakes from sibling <aggregate>test/ packages per TD/TP test-pyramid
// canon (ADR 0062).
func TestArch_OrdersAggregatesDoNotImportPgx(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_OrdersAggregatesDoNotImportPgx", checkOrdersAggregatesDoNotImportPgx)
}

func checkOrdersAggregatesDoNotImportPgx(t *testing.T, root, ext string) []finding {
	t.Helper()
	banned := []string{
		"github.com/jackc/pgx",
		"github.com/leadkart/leadkart-go/internal/orders/adapters",
	}
	var out []finding
	examined := 0
	walkSources(t, root, "internal/orders/domain", ext, false, func(rel string, src []byte) {
		examined++
		_, f := parseFile(t, rel, src)
		for _, imp := range importPaths(f) {
			for _, b := range banned {
				if strings.HasPrefix(imp, b) {
					out = append(out, finding{rel + ":" + imp, "orders/domain imports " + imp + " (ADR 0047/0063 §1: driver vocabulary belongs in orders/adapters)"})
				}
			}
		}
	})
	return append(out, vacuous(examined, "orders domain file")...)
}

// ----------------------------------------------------------------------------
// TestArch_OrdersInvoiceNumberHasGaplessAllocation
// ----------------------------------------------------------------------------
//
// `internal/orders/adapters/sql/invoice_number_sequences.sql` MUST allocate via
// row-UPDATE-RETURNING, run inside the caller's UoW closure. It MUST NOT use
// Postgres `nextval()` on a SEQUENCE — those are non-transactional and burn
// numbers on rollback, breaking the GSTR-1 gapless invoice-number rule.
//
// Per ADR 0063 §3 + BRD §A-014.
func TestArch_OrdersInvoiceNumberHasGaplessAllocation(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_OrdersInvoiceNumberHasGaplessAllocation", checkOrdersInvoiceNumberGapless)
}

func checkOrdersInvoiceNumberGapless(t *testing.T, root, _ string) []finding {
	t.Helper()
	const rel = "internal/orders/adapters/sql/invoice_number_sequences.sql"
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel))) //nolint:gosec // arch-test path
	if err != nil {
		return []finding{{rel, "unreadable: " + err.Error() + " — the gapless-allocation SQL is the rule's own subject"}}
	}
	body := string(raw)
	var out []finding

	// Negative rule — no nextval() / no SEQUENCE allocation.
	for _, b := range []string{"nextval(", "CREATE SEQUENCE", "CREATE TEMP SEQUENCE"} {
		if strings.Contains(body, b) {
			out = append(out, finding{rel + ":" + b, "contains forbidden " + b + " — gapless allocation MUST use row-UPDATE-RETURNING per ADR 0063 §3, NOT a SEQUENCE (non-transactional → gaps on rollback → GSTR-1 audit fail)"})
		}
	}

	// Positive rule — the exact gapless shape, anchored to the allocate
	// statement, so an unrelated UPDATE elsewhere in the file cannot satisfy it.
	allocate := regexp.MustCompile(`(?is)UPDATE\s+orders\.invoice_number_sequences\s+SET\s+last_used\s*=\s*last_used\s*\+\s*1\b[^;]*RETURNING\s+last_used`)
	if !allocate.MatchString(body) {
		out = append(out, finding{rel + ":allocate", "missing the gapless allocation shape — ADR 0063 §3 requires `UPDATE orders.invoice_number_sequences SET last_used = last_used + 1 ... RETURNING last_used`"})
	}
	return out
}
