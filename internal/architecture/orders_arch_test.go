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
//
// arch-test:no-negative-fixture — the assertion target is a
// production-code import statement (Orders domain → pgx). Creating a
// fixture file that imports pgx in `internal/orders/domain/...` would
// itself violate the rule; the test would then catch its own fixture
// and the fixture would need to be ignored, defeating the purpose.
// The rule's negative case is the very thing the test prevents.
func TestArch_OrdersAggregatesDoNotImportPgx(t *testing.T) {
	t.Parallel()

	banned := []string{
		"github.com/jackc/pgx",
		"github.com/leadkart/leadkart-go/internal/orders/adapters",
	}

	ordersDomainDir := filepath.Join(internalDir(t), "orders", "domain")
	if _, err := os.Stat(ordersDomainDir); os.IsNotExist(err) {
		t.Fatalf("internal/orders/domain not present — every module owns a domain/ tree; its absence is the violation, not a reason to pass")
	}

	type violation struct {
		file string
		imp  string
	}
	var violations []violation

	walkGoFiles(t, ordersDomainDir, false, func(path string, src []byte) {
		for _, imp := range parseImports(t, path, src) {
			for _, b := range banned {
				if strings.HasPrefix(imp, b) {
					violations = append(violations, violation{file: path, imp: imp})
				}
			}
		}
	})

	if len(violations) > 0 {
		t.Logf("ORDERS-DOMAIN-IMPORT VIOLATIONS — %d", len(violations))
		t.Logf("Per ADR 0047 + ADR 0063 §1: orders/domain MUST stay pure Go +")
		t.Logf("identity-domain imports only. Driver vocabulary + sqlc-generated")
		t.Logf("code belong in orders/adapters.")
		for _, v := range violations {
			t.Errorf("%s — forbidden import %q", v.file, v.imp)
		}
	}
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
//
// arch-test:no-negative-fixture — the assertion target is the SQL shape of a
// SINGLE specific production file. A path-anchored matcher reads only that one
// canonical file, so a sibling fixture with the forbidden `nextval(` shape
// would not trigger the rule.
func TestArch_OrdersInvoiceNumberHasGaplessAllocation(t *testing.T) {
	t.Parallel()

	path := filepath.Join(internalDir(t), "orders", "adapters", "sql", "invoice_number_sequences.sql")
	raw, err := os.ReadFile(path) //nolint:gosec // arch-test fixture path
	if err != nil {
		t.Fatalf("read %s: %v — the gapless-allocation SQL is the rule's own subject; an unreadable file is the violation", path, err)
	}
	body := string(raw)

	// Negative rule — no nextval() / no SEQUENCE allocation.
	bannedShapes := []string{
		"nextval(",
		"CREATE SEQUENCE",
		"CREATE TEMP SEQUENCE",
	}
	for _, b := range bannedShapes {
		if strings.Contains(body, b) {
			t.Errorf("%s contains forbidden %q — gapless allocation MUST use row-UPDATE-RETURNING per ADR 0063 §3, NOT a SEQUENCE (non-transactional → gaps on rollback → GSTR-1 audit fail)", filepath.Base(path), b)
		}
	}

	// Positive rule — the exact gapless shape, anchored to the allocate
	// statement, so an unrelated UPDATE elsewhere in the file cannot satisfy it.
	allocate := regexp.MustCompile(`(?is)UPDATE\s+orders\.invoice_number_sequences\s+SET\s+last_used\s*=\s*last_used\s*\+\s*1\b[^;]*RETURNING\s+last_used`)
	if !allocate.MatchString(body) {
		t.Errorf("%s missing the gapless allocation shape — ADR 0063 §3 requires `UPDATE orders.invoice_number_sequences SET last_used = last_used + 1 ... RETURNING last_used`", filepath.Base(path))
	}
}
