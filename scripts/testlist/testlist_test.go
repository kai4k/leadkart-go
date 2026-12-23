package testlist

// Serial by choice, not by accident: canon makes an integration-test file serial unless it carries an
// audited parallel marker, and these tests share nothing that would gain from running at once.

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"
)

const listOutput = `TestZeta
TestAlpha
TestHTTP_Login_Works
ExampleThing
FuzzParse
TestAlpha
ok  	github.com/leadkart/leadkart-go/cmd/api	0.512s
TestHTTP_Login
BenchmarkNotATest
--- some build noise
`

func TestParseNames_SortedUniqueAndOnlyTests(t *testing.T) {
	t.Parallel()
	got := ParseNames(listOutput)
	want := []string{"ExampleThing", "FuzzParse", "TestAlpha", "TestHTTP_Login", "TestHTTP_Login_Works", "TestZeta"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ParseNames = %v, want %v", got, want)
	}
}

// Every test must run on exactly one runner, whatever the slice count.
func TestDeal_EveryNameInExactlyOneSlice(t *testing.T) {
	t.Parallel()
	names := ParseNames(listOutput)
	for of := 1; of <= len(names); of++ {
		seen := map[string]int{}
		for slice := 1; slice <= of; slice++ {
			part, err := Deal(names, slice, of)
			if err != nil {
				t.Fatalf("Deal(%d of %d): %v", slice, of, err)
			}
			for _, n := range part {
				seen[n]++
			}
		}
		for _, n := range names {
			if seen[n] != 1 {
				t.Errorf("of=%d: %s is in %d slices, want exactly 1", of, n, seen[n])
			}
		}
	}
}

func TestDeal_SlicesDifferInSizeByAtMostOne(t *testing.T) {
	t.Parallel()
	names := make([]string, 0, 218)
	for i := range 218 {
		names = append(names, "Test"+strings.Repeat("x", i%7)+string(rune('A'+i%26))+strings.Repeat("y", i/26))
	}
	const of = 5
	minLen, maxLen := len(names), 0
	for slice := 1; slice <= of; slice++ {
		part, err := Deal(names, slice, of)
		if err != nil {
			t.Fatal(err)
		}
		minLen, maxLen = min(minLen, len(part)), max(maxLen, len(part))
	}
	if maxLen-minLen > 1 {
		t.Fatalf("slice sizes range %d..%d, want a difference of at most 1", minLen, maxLen)
	}
}

// A runner that would run nothing must fail, never report green.
func TestDeal_RefusesAnEmptySliceAndBadArguments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		names     []string
		slice, of int
	}{
		{"more slices than tests", []string{"TestA"}, 2, 2},
		{"no tests at all", nil, 1, 1},
		{"slice zero", []string{"TestA"}, 0, 2},
		{"slice past the end", []string{"TestA"}, 3, 2},
		{"zero slices", []string{"TestA"}, 1, 0},
	}
	for _, tc := range cases {
		if _, err := Deal(tc.names, tc.slice, tc.of); err == nil {
			t.Errorf("%s: Deal returned no error", tc.name)
		}
	}
}

// The pattern must select exactly the named tests: a name that is a prefix
// of another (TestHTTP_Login / TestHTTP_Login_Works) must not pull it in.
func TestPattern_MatchesExactlyTheNamedTests(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(Pattern([]string{"TestHTTP_Login", "TestAlpha"}))
	for name, want := range map[string]bool{
		"TestHTTP_Login":       true,
		"TestAlpha":            true,
		"TestHTTP_Login_Works": false,
		"TestAlphabet":         false,
		"XTestAlpha":           false,
	} {
		if got := re.MatchString(name); got != want {
			t.Errorf("Pattern matches %q = %v, want %v", name, got, want)
		}
	}
}

// Names must list a real package's tests, so a broken `go test -list` call
// fails here instead of silently slicing nothing.
func TestNames_ListsThisPackageAndRefusesNoPackage(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	names, err := Names(ctx, nil, "./...")
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	if len(names) < 4 {
		t.Fatalf("Names = %v, want this package's tests", names)
	}
	if _, err := Names(ctx, nil); err == nil {
		t.Error("Names with no package returned no error")
	}
}

// The flags are the caller's build flags, passed through to `go test -list`
// rather than fixed here: the local slicer lists without -race, CI's shards
// list with what they run. internal/common/audit's tests are all behind
// //go:build integration, so a listing that ignores the flag finds nothing.
func TestNames_PassesTheBuildFlagsThrough(t *testing.T) {
	t.Parallel()
	// the listing compiles the package it lists, so the bound is the compile, not a query
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	names, err := Names(ctx, []string{"-tags=integration"}, "../../internal/common/audit")
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	if len(names) == 0 {
		t.Fatal("Names found nothing: -tags=integration did not reach go test -list")
	}
}
