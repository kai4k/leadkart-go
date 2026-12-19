package listquery

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// sealSeq keeps every key this file seals unique: the seal is process-wide, one instance per key.
var sealSeq atomic.Int64

// sealSpec builds a spec with a key no other test seals.
func sealSpec(name string) *ListSpec {
	return &ListSpec{
		Key:   fmt.Sprintf("seal.%s_%d", name, sealSeq.Add(1)),
		Route: "GET /api/v1/seal",
		Sorts: []SortOption{
			{Sort: Sort{Key: "created", Dir: Desc}, Kind: pagination.ValueTime},
			{Sort: Sort{Key: "name", Dir: Asc}, Kind: pagination.ValueText},
		},
		ViewSorts: map[string][]string{"archived": {"name:asc"}},
		Filters:   []string{"owner", "team"},
		PageKeys:  []string{"owner"},
		URLValues: map[string]Param{"stage": Enum("new"), "slots": Number(1, 9)},
	}
}

func mustSeal(t *testing.T, s *ListSpec) *ListSpec {
	t.Helper()
	if err := Seal(s); err != nil {
		t.Fatalf("Seal(%s): %v", s.Key, err)
	}
	return s
}

// wantRefusedPanic runs every spec entry point on s and wants each to panic (under tests) naming the
// key and the reason.
func wantRefusedPanic(t *testing.T, s *ListSpec, key, reason string) {
	t.Helper()
	for name, call := range map[string]func(){
		"ParseSortQuery":    func() { _, _ = s.ParseSortQuery(url.Values{}) },
		"ParseSortQueryFor": func() { _, _ = s.ParseSortQueryFor("archived", url.Values{}) },
		"Multi":             func() { _, _ = s.Multi(url.Values{}, "owner", func(string) bool { return true }) },
		"ParseDateRange":    func() { _, _ = s.ParseDateRange(url.Values{}, "created") },
		"ParseAmountRange":  func() { _, _ = s.ParseAmountRange(url.Values{}, "amount") },
		"Flag":              func() { _, _ = s.Flag(url.Values{}, "owner") },
		"Owners":            func() { _, _ = s.Owners(url.Values{}) },
		"Members":           func() { _, _ = s.Members(url.Values{}, "owner") },
		"PrefixQuery":       func() { _, _ = s.PrefixQuery(url.Values{}, "owner", 2, 10) },
		"PhoneQuery":        func() { _, _ = s.PhoneQuery(url.Values{}, "owner") },
	} {
		got := func() (msg string) {
			defer func() {
				if r := recover(); r != nil {
					msg = fmt.Sprint(r)
				}
			}()
			call()
			return ""
		}()
		if got == "" {
			t.Errorf("%s on a %s spec did not panic under tests", name, reason)
			continue
		}
		if !strings.Contains(got, key) || !strings.Contains(got, reason) {
			t.Errorf("%s panicked %q, want it to name %q and %q", name, got, key, reason)
		}
	}
}

// A spec no one sealed is refused at every entry: it never reached the registry.
func TestSeal_AnUnsealedSpecIsRefused(t *testing.T) {
	t.Parallel()
	s := sealSpec("unsealed")
	wantRefusedPanic(t, s, s.Key, "unsealed")
	if err := Sealed(s); !errors.Is(err, ErrSpecNotRegistered) || !strings.Contains(err.Error(), "unsealed") {
		t.Fatalf("Sealed(unsealed) = %v, want ErrSpecNotRegistered (unsealed)", err)
	}
	var none *ListSpec
	if err := Sealed(none); !errors.Is(err, ErrSpecNotRegistered) {
		t.Fatalf("Sealed(nil) = %v, want ErrSpecNotRegistered", err)
	}
	if err := Seal(nil); err == nil {
		t.Fatal("Seal(nil) = nil, want an error")
	}
}

// A copy of a sealed spec, however made, is not the registered instance: refused, and it cannot be
// sealed in its own right (its key is taken).
func TestSeal_ACopyIsRefused(t *testing.T) {
	t.Parallel()
	s := mustSeal(t, sealSpec("copied"))
	exp := *s
	wantRefusedPanic(t, &exp, s.Key, "copied")
	if err := Sealed(&exp); !errors.Is(err, ErrSpecNotRegistered) || !strings.Contains(err.Error(), "copied") {
		t.Fatalf("Sealed(copy) = %v, want ErrSpecNotRegistered (copied)", err)
	}
	if err := Seal(&exp); err == nil {
		t.Fatal("Seal(copy) = nil, want it refused")
	}
	byValue := func(v ListSpec) *ListSpec { return &v }(*s)
	wantRefusedPanic(t, byValue, s.Key, "copied")
	if err := Sealed(s); err != nil {
		t.Fatalf("the original after copies: %v", err)
	}
}

// A sealed spec changed afterwards, in any field that shapes parsing, sorting, filtering or the key,
// is refused: the fingerprint taken at seal time no longer matches. Sealing it again does not launder
// the change.
func TestSeal_AMutationAfterSealIsRefused(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*ListSpec){
		"Key":               func(s *ListSpec) { s.Key += "_x" },
		"Route":             func(s *ListSpec) { s.Route = "GET /api/v1/other" },
		"Sorts appended":    func(s *ListSpec) { s.Sorts = append(s.Sorts, SortOption{Sort: Sort{Key: "name", Dir: Desc}}) },
		"Sorts truncated":   func(s *ListSpec) { s.Sorts = s.Sorts[:1] },
		"a sort's key":      func(s *ListSpec) { s.Sorts[1].Sort.Key = "city" },
		"a sort's dir":      func(s *ListSpec) { s.Sorts[0].Sort.Dir = Asc },
		"a sort's kind":     func(s *ListSpec) { s.Sorts[0].Kind = pagination.ValueText },
		"a view added":      func(s *ListSpec) { s.ViewSorts["handover"] = []string{"created:desc"} },
		"a view removed":    func(s *ListSpec) { delete(s.ViewSorts, "archived") },
		"a view's sorts":    func(s *ListSpec) { s.ViewSorts["archived"][0] = "created:desc" },
		"a view renamed":    func(s *ListSpec) { s.ViewSorts["archive"] = s.ViewSorts["archived"]; delete(s.ViewSorts, "archived") },
		"Filters appended":  func(s *ListSpec) { s.Filters = append(s.Filters, "city") },
		"a filter":          func(s *ListSpec) { s.Filters[0] = "seller" },
		"PageKeys":          func(s *ListSpec) { s.PageKeys = append(s.PageKeys, "team") },
		"a page key":        func(s *ListSpec) { s.PageKeys[0] = "team" },
		"a url key added":   func(s *ListSpec) { s.URLValues["city"] = Date() },
		"a url key's kind":  func(s *ListSpec) { s.URLValues["stage"] = Bool() },
		"a url key's enum":  func(s *ListSpec) { s.URLValues["stage"].values[0] = "lost" },
		"a url key's bound": func(s *ListSpec) { s.URLValues["slots"] = Number(1, 10) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := mustSeal(t, sealSpec("mutated"))
			key := s.Key
			mutate(s)
			wantRefusedPanic(t, s, key, "mutated")
			if err := Seal(s); err == nil {
				t.Fatal("sealing a mutated spec again = nil, want it refused")
			}
		})
	}
}

// The registered instance, unchanged, parses; sealing it again is a no-op.
func TestSeal_ASealedSpecIsAccepted(t *testing.T) {
	t.Parallel()
	s := mustSeal(t, sealSpec("accepted"))
	mustSeal(t, s)
	if err := Sealed(s); err != nil {
		t.Fatalf("Sealed: %v", err)
	}
	if got, err := s.ParseSortQuery(url.Values{"sort": {"name"}}); err != nil || got.Sort.String() != "name:asc" {
		t.Fatalf("ParseSortQuery: %v, %v", got.Sort, err)
	}
	if got, err := s.ParseSortQueryFor("archived", url.Values{}); err != nil || got.Sort.String() != "name:asc" {
		t.Fatalf("ParseSortQueryFor: %v, %v", got.Sort, err)
	}
}

// One instance per key: a second spec with a sealed key is refused, naming the key.
func TestSeal_ADuplicateKeyIsRefused(t *testing.T) {
	t.Parallel()
	s := mustSeal(t, sealSpec("duplicate"))
	twin := sealSpec("duplicate")
	twin.Key = s.Key
	err := Seal(twin)
	if err == nil || !strings.Contains(err.Error(), s.Key) {
		t.Fatalf("Seal(twin) = %v, want it refused naming %s", err, s.Key)
	}
	wantRefusedPanic(t, twin, s.Key, "unsealed")
}

// In production a refused spec is no client's fault: the entry answers ErrSpecNotRegistered (never a
// *Error, so httpanswer.ListQueryProblem leaves it to the caller's 500), naming the key and reason.
//
// arch-test:serial — swaps the package's strict seam; a parallel test would race on it.
func TestSeal_InProductionARefusalIsAnError(t *testing.T) {
	prev := strict
	strict = func() bool { return false }
	t.Cleanup(func() { strict = prev })

	sealedOne := mustSeal(t, sealSpec("production"))
	cp := *sealedOne
	mutated := mustSeal(t, sealSpec("production"))
	mutated.Filters = nil
	for reason, s := range map[string]*ListSpec{"unsealed": sealSpec("production"), "copied": &cp, "mutated": mutated} {
		for name, parse := range map[string]func() error{
			"ParseSortQuery":    func() error { _, err := s.ParseSortQuery(url.Values{}); return err },
			"ParseSortQueryFor": func() error { _, err := s.ParseSortQueryFor("archived", url.Values{}); return err },
			"Members":           func() error { _, err := s.Members(url.Values{}, "owner"); return err },
			"PrefixQuery":       func() error { _, err := s.PrefixQuery(url.Values{}, "owner", 2, 10); return err },
		} {
			err := parse()
			var le *Error
			if !errors.Is(err, ErrSpecNotRegistered) || errors.As(err, &le) {
				t.Errorf("%s on a %s spec: %v, want ErrSpecNotRegistered and no *Error", name, reason, err)
				continue
			}
			if !strings.Contains(err.Error(), s.Key) || !strings.Contains(err.Error(), reason) {
				t.Errorf("%s on a %s spec: %q, want the key and the reason", name, reason, err)
			}
		}
	}
}

// The per-call check: an address compare and a content hash, no allocation.
func BenchmarkSealed(b *testing.B) {
	s := sealSpec("bench")
	s.ViewSorts["handover"] = []string{"created:desc"}
	s.Filters = append(s.Filters, "stage", "source", "city", "created_from", "created_to", "phone", "q")
	if err := Seal(s); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := Sealed(s); err != nil {
			b.Fatal(err)
		}
	}
}

// In production a parser asked for a key its spec does not declare answers ErrUndeclaredFilter (never a
// *Error: the client sent nothing wrong, so httpanswer.ListQueryProblem leaves it to the caller's 500),
// naming the spec and the key, whether the query carries the key or not.
//
// arch-test:serial — swaps the package's strict seam; a parallel test would race on it.
func TestFilters_InProductionAnUndeclaredKeyIsAnError(t *testing.T) {
	prev := strict
	strict = func() bool { return false }
	t.Cleanup(func() { strict = prev })

	s := mustSeal(t, sealSpec("undeclared"))
	for key, parse := range map[string]func(url.Values) error{
		"city":     func(q url.Values) error { _, err := s.Multi(q, "city", func(string) bool { return true }); return err },
		"due_from": func(q url.Values) error { _, err := s.ParseDateRange(q, "due"); return err },
		"q":        func(q url.Values) error { _, err := s.PrefixQuery(q, "q", 2, 10); return err },
	} {
		for _, q := range []url.Values{{}, {key: {"x"}}} {
			err := parse(q)
			var le *Error
			if !errors.Is(err, ErrUndeclaredFilter) || errors.As(err, &le) {
				t.Errorf("%s in %v: %v, want ErrUndeclaredFilter and no *Error", key, q, err)
				continue
			}
			if !strings.Contains(err.Error(), s.Key) || !strings.Contains(err.Error(), `"`+key+`"`) {
				t.Errorf("%s: %q, want the spec's key and the filter's", key, err)
			}
		}
	}
}

// Round 5: SealedKeys is a sorted snapshot of every sealed key, the set the registry holds to exactly
// the registered one. A spec never sealed is not in it, and changing the snapshot changes no seal.
func TestSeal_SealedKeysIsASnapshot(t *testing.T) {
	t.Parallel()
	s := mustSeal(t, sealSpec("snapshot"))
	unsealed := sealSpec("snapshot")
	keys := SealedKeys()
	if !slices.Contains(keys, s.Key) || slices.Contains(keys, unsealed.Key) {
		t.Fatalf("SealedKeys() = %v, want %s in it and %s not", keys, s.Key, unsealed.Key)
	}
	if !slices.IsSorted(keys) {
		t.Fatalf("SealedKeys() = %v, want it sorted", keys)
	}
	keys[slices.Index(keys, s.Key)] = "seal.changed"
	if !slices.Contains(SealedKeys(), s.Key) || Sealed(s) != nil {
		t.Fatalf("a changed snapshot changed the seal of %s", s.Key)
	}
}
