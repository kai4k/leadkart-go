package pgtest

import (
	"fmt"
	"strings"
	"testing"
)

// probeEnv is the variable [probe] sets for the length of the probe. Its value never matters: the
// probe is watching t.Setenv's own check, and t.Setenv restores whatever was there before.
const probeEnv = "LK_PGTEST_SERIAL_PROBE"

// parallelDenial is the part of the testing package's message that says the reason a test may not
// call t.Setenv is parallelism. testing.(*common).checkParallel raises it when the test, or any test
// containing it, has called t.Parallel.
const parallelDenial = "can not use t.Parallel"

// setenv is the one method the probe needs, so serial_test.go can drive it with a fake.
type setenv interface{ Setenv(key, value string) }

// requireSerial fails t when t, or any test containing it, runs in parallel, and names the caller's
// operation in the message (what, e.g. "TruncateAll"). [Container.TruncateAll] and
// [Container.GiveBack] call it first: both need the package's database to themselves — one wipes
// every table of it, the other VACUUM FULLs under an ACCESS EXCLUSIVE lock — while a parallel test
// of the same binary is reading it, so a call from a parallel test corrupts another test's rows, and
// the failure surfaces somewhere else entirely. Until this guard, that rule lived only in prose.
//
// The check is the standard library's own: t.Setenv calls testing.(*common).checkParallel, which
// panics when the test or any ancestor called t.Parallel. That also means a test that truncates and
// then calls t.Parallel itself panics, so the rule holds in both directions. Nothing here inspects
// testing's internals; a panic is caught, never swallowed (see probe).
//
// Limit: testing.TB's only implementations are *testing.T and *testing.B, and only *testing.T has a
// settable environment, so a *testing.B caller is not guarded.
func requireSerial(t testing.TB, what string) {
	t.Helper()
	tt, ok := t.(*testing.T)
	if !ok {
		return
	}
	reason, denied := probe(tt)
	if !denied {
		return
	}
	if strings.Contains(reason, parallelDenial) {
		t.Fatalf("pgtest.%s: %s, so this call corrupts the tests running beside it; call it from a test that does not call t.Parallel, or from a test with no parallel ancestor", what, reason)
	}
	// Fail closed: the probe panicked for a reason this guard does not recognise, which may be a
	// newer testing package wording. Whatever it was, the call is unproven safe.
	t.Fatalf("pgtest.%s: probing for parallel execution panicked: %s; this guard no longer recognises the testing package's wording, so the call is refused", what, reason)
}

// probe reports whether s refuses a t.Setenv because of parallelism, and the panic's text. Any panic
// counts as refused: the caller fails the test either way, so a wording change degrades a clear
// message, never the check.
func probe(s setenv) (reason string, denied bool) {
	defer func() {
		if r := recover(); r != nil {
			reason, denied = fmt.Sprint(r), true
		}
	}()
	s.Setenv(probeEnv, "1")
	return "", false
}
