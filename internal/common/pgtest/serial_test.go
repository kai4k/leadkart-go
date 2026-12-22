package pgtest

import (
	"strings"
	"testing"
)

// fakeEnv stands in for *testing.T's Setenv: the probe needs nothing from it but the panic a
// parallel test raises (setenv is the seam requireSerial leaves for this file).
type fakeEnv struct{ panic any }

func (f fakeEnv) Setenv(string, string) {
	if f.panic != nil {
		panic(f.panic)
	}
}

func TestProbe(t *testing.T) {
	t.Run("a serial test is not denied, and probes with a restored variable", func(t *testing.T) {
		t.Parallel()
		env := &recordingEnv{}
		if reason, denied := probe(env); denied {
			t.Errorf("probe denied a fake that accepts Setenv: %s", reason)
		}
		if env.lastKey != probeEnv {
			t.Errorf("probe set %q, want %q", env.lastKey, probeEnv)
		}
	})

	t.Run("a parallel test is denied, with the testing package's own reason", func(t *testing.T) {
		t.Parallel()
		// This subtest is parallel, so the real t denies the probe — the same check TruncateAll
		// and GiveBack now run, against the real testing package rather than a fake.
		reason, denied := probe(t)
		if !denied {
			t.Fatal("probe accepted a parallel test: the guard would never fire")
		}
		if !strings.Contains(reason, parallelDenial) {
			t.Errorf("probe reported %q, want the testing package's parallelism message", reason)
		}
	})

	t.Run("an unrecognised panic is still denied, so the guard fails closed", func(t *testing.T) {
		t.Parallel()
		reason, denied := probe(fakeEnv{panic: "testing: something else entirely"})
		if !denied {
			t.Fatal("probe accepted a panic it did not recognise: the call would be treated as safe")
		}
		if reason != "testing: something else entirely" {
			t.Errorf("probe reported %q, want the panic's own text", reason)
		}
	})
}

// TestRequireSerial_SerialTestPasses is the positive case: a test that is not parallel is not
// refused, so the guard does not fault the serial tests that legitimately truncate or give back.
//
// arch-test:serial — t.Parallel() is what the test is asserting the absence of: the guard
// refuses a parallel caller by design, so this test must stay serial to pass.
func TestRequireSerial_SerialTestPasses(t *testing.T) {
	reason, denied := probe(t)
	if denied {
		t.Fatalf("probe denied a serial top-level test: %s", reason)
	}
	requireSerial(t, "TruncateAll")
	requireSerial(t, "GiveBack")
}

type recordingEnv struct{ lastKey string }

func (r *recordingEnv) Setenv(key, value string) { r.lastKey = key }
