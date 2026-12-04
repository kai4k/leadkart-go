//go:build integration

package pgtest

// QueuedBehind exposes one probe of [RequireQueued] to the package's tests: a negative check that
// must not wait out a deadline asks once, at a moment the test has already proved.
var QueuedBehind = queuedBehind
