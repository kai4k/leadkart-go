//go:build integration

package pgtest

// QueuedBehind exposes one probe of [RequireQueued] to the package's tests: a negative check that
// must not wait out a deadline asks once, at a moment the test has already proved.
var QueuedBehind = queuedBehind

// CheckSortGateRow exposes one row of [SortGate] to the package's tests, so a recorder can prove the
// gate reports what it must refuse.
var CheckSortGateRow = checkSortGateRow

// ClaimFinding exposes the check [Seeded] makes of whose statistics a table holds.
var ClaimFinding = claimFinding

// CheckMinRows exposes the row-count check of [SortGate] to the package's tests.
var CheckMinRows = checkMinRows
