package listquery

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/maphash"
	"maps"
	"slices"
	"strconv"
	"sync"
	"testing"
)

// ErrSpecNotRegistered is a list parsed through a spec that is not the registered one: never sealed,
// a copy of the sealed instance, or the sealed instance changed after its seal. It is the server's
// fault, never the client's: httpanswer.ListQueryProblem leaves it, and the caller logs it and answers
// 500. Under tests the entry panics instead, naming the key and the reason.
var ErrSpecNotRegistered = errors.New("list spec not registered")

// ErrUndeclaredFilter is a parser asked for a query key its spec does not declare among its Filters: the
// handler is out of step with its spec (and so its OpenAPI operation), the server's fault, never the
// client's. Like [ErrSpecNotRegistered] it is never a *[Error]: httpanswer.ListQueryProblem leaves it,
// the caller logs it and answers 500; under tests the parser panics instead, naming the key.
var ErrUndeclaredFilter = errors.New("list filter not declared")

// The reasons a spec is refused.
const (
	reasonUnsealed = "unsealed (it never reached the registry: register it in its module's ListSpecs)"
	reasonCopied   = "copied (a copy of the sealed spec: parse through the registered *ListSpec)"
	reasonMutated  = "mutated (changed after its seal: a spec is declared once, in its module's listspecs.go)"
)

// strict is whether a refused spec panics: under tests, so a wrong spec fails the test that uses it.
// The production path is tested by swapping it.
var strict = testing.Testing

// sealed is every sealed spec by key: one instance per key, process-wide.
var sealed = struct {
	sync.Mutex
	byKey map[string]*ListSpec
}{byKey: map[string]*ListSpec{}}

// fingerprintSeed seeds every spec's content hash; one per process.
var fingerprintSeed = maphash.MakeSeed()

// Seal marks s live (ADR 0089 §4): it records s's own address and a fingerprint of its content, and
// every parser of a list's query (the *ListSpec methods: the sort, filter, range, owner, member and
// search parsers) refuses any spec but the sealed instance, unchanged. cmd/api seals every registered
// spec through internal/host/listregistry while it wires, before it serves. Sealing the same instance
// again is a no-op; a copy of a sealed spec, a sealed spec changed since, and a second instance with a
// sealed key are refused.
func Seal(s *ListSpec) error {
	if s == nil {
		return fmt.Errorf("%w: Seal(nil)", ErrSpecNotRegistered)
	}
	sealed.Lock()
	defer sealed.Unlock()
	if s.self != nil {
		return s.verify()
	}
	if _, taken := sealed.byKey[s.Key]; taken {
		return fmt.Errorf("listquery: %q is sealed by another spec: one instance per key", s.Key)
	}
	s.self, s.sum = s, s.fingerprint()
	sealed.byKey[s.Key] = s
	return nil
}

// Sealed answers nil when s is a sealed spec's own instance, unchanged since its seal, and otherwise
// [ErrSpecNotRegistered] naming the key and the reason. It never panics: wiring tests prove with it
// that every registered spec is live.
func Sealed(s *ListSpec) error { return s.verify() }

// live is the check every entry that parses through s runs first: under tests a refusal panics.
func (s *ListSpec) live() error {
	err := s.verify()
	if err != nil && strict() {
		panic(err.Error())
	}
	return err
}

func (s *ListSpec) verify() error {
	switch {
	case s == nil:
		return refuseSpec("", reasonUnsealed)
	case s.self == nil:
		return refuseSpec(s.Key, reasonUnsealed)
	case s.self != s:
		return refuseSpec(s.Key, reasonCopied)
	case s.sum != s.fingerprint():
		return refuseSpec(s.Key, reasonMutated)
	}
	return nil
}

func refuseSpec(key, reason string) error {
	return fmt.Errorf("%w: %q %s", ErrSpecNotRegistered, key, reason)
}

// fingerprint hashes every field of the spec: the key, the route, each sort (key, direction, kind),
// each view and its sorts (in any map order), the filters, the page keys and the url values. Each string is
// length-prefixed, so no two different specs write the same bytes.
func (s *ListSpec) fingerprint() uint64 {
	var h maphash.Hash
	h.SetSeed(fingerprintSeed)
	writeString(&h, s.Key)
	writeString(&h, s.Route)
	writeUint(&h, uint64(len(s.Sorts)))
	for _, o := range s.Sorts {
		writeString(&h, o.Sort.Key)
		writeString(&h, string(o.Sort.Dir))
		writeUint(&h, uint64(o.Kind))
	}
	writeStrings(&h, s.Filters)
	writeStrings(&h, s.PageKeys)
	var views uint64 // a sum of per-view hashes: the map's order does not count
	for view, values := range s.ViewSorts {
		var v maphash.Hash
		v.SetSeed(fingerprintSeed)
		writeString(&v, view)
		writeStrings(&v, values)
		views += v.Sum64()
	}
	writeUint(&h, uint64(len(s.ViewSorts)))
	writeUint(&h, views)
	writeUint(&h, uint64(len(s.URLValues)))
	for _, key := range slices.Sorted(maps.Keys(s.URLValues)) {
		p := s.URLValues[key]
		writeString(&h, key)
		writeUint(&h, uint64(p.kind))
		writeStrings(&h, p.values)
		writeString(&h, strconv.FormatInt(p.min, 10))
		writeString(&h, strconv.FormatInt(p.max, 10))
	}
	return h.Sum64()
}

func writeUint(h *maphash.Hash, n uint64) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], n)
	_, _ = h.Write(b[:]) // maphash.Hash writes never fail
}

func writeString(h *maphash.Hash, s string) {
	writeUint(h, uint64(len(s)))
	_, _ = h.WriteString(s) // maphash.Hash writes never fail
}

func writeStrings(h *maphash.Hash, ss []string) {
	writeUint(h, uint64(len(ss)))
	for _, s := range ss {
		writeString(h, s)
	}
}

// SealedKeys is a snapshot of every sealed key, sorted: what internal/host/listregistry holds to exactly
// the registered keys once it has sealed them, so a spec sealed anywhere else refuses the binary's
// start. It hands out no spec and no way to unseal one.
func SealedKeys() []string {
	sealed.Lock()
	defer sealed.Unlock()
	return slices.Sorted(maps.Keys(sealed.byKey))
}
