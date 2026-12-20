package authn

import "slices"

// unauditedReadOnlyRoutes are the POST routes that only calculate and answer, so they leave no audit row
// (ADR 0087 amendment 2026-12-20, owner: "read-only entries do not need to be audited"). Each entry is one
// whole ServeMux pattern: no prefix, suffix or wildcard matching. A route belongs here only if its handler
// persists nothing, sends nothing, starts no job, discloses nothing whose access is tracked (an unmasked
// contact, an export, a download), is no part of sign-in or credentials, and is refused under a foreign
// operator scope (not [TenantScopeWritable]). Adding one takes a test over its handler that fails on any
// write. The gate (cmd/api/write_audit_gate_test.go) refuses an entry no route serves.
var unauditedReadOnlyRoutes = []string{
	"POST /api/v1/purchase/bill-previews", // PreviewBillHandler: reads the receipts and supplier, totals
}

// UnauditedReadOnlyRoutes returns a copy of the list, for the tests that assert it.
func UnauditedReadOnlyRoutes() []string { return slices.Clone(unauditedReadOnlyRoutes) }

// isUnauditedReadOnly reports whether pattern is exactly one of [unauditedReadOnlyRoutes].
func isUnauditedReadOnly(pattern string) bool {
	return slices.Contains(unauditedReadOnlyRoutes, pattern)
}
