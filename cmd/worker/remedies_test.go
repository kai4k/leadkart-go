package main

import (
	"io"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"
	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
)

// deadLettersRunbook is the on-call page every dead letter that waits for a person points at.
const deadLettersRunbook = "../../docs/runbooks/dead-letters.md"

// wiredModules wires every module's worker side over a pool and a cache that never connect (construction
// touches neither): the handlers and saga counters the worker registers, read without a database.
func wiredModules(t *testing.T) []moduleWiring {
	t.Helper()
	pool, err := pg.NewPool(t.Context(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1", pg.PoolConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	rc := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaintNotificationsConfig: &maintnotifications.Config{Mode: maintnotifications.ModeDisabled}})
	t.Cleanup(func() { _ = rc.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	hc, err := cache.New(cache.Config{L1MaxItems: 100, L2: rc, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hc.Close)
	modules, _, err := wireModules(newHostDeps(pool, hc, log, time.Now), river.NewWorkers(), "test-signing-key-at-least-32-bytes-long")
	if err != nil {
		t.Fatal(err)
	}
	return modules
}

// Every handler the worker runs that is not marked replay-safe leaves its dead letters for a person
// (ADR 0071), so docs/runbooks/dead-letters.md carries a "### <handler name>" section for each: what it does,
// what a missed event leaves, the check, the remedy, who to tell. A section for a handler that no longer
// exists fails too, so the runbook never sends on-call after a ghost.
func TestWorker_EveryHandlerThatIsNotReplaySafeHasARemedy(t *testing.T) {
	t.Parallel()
	var all []string
	modules := wiredModules(t)
	for _, m := range modules {
		for _, h := range m.handlers {
			all = append(all, h.HandlerName())
		}
	}
	safe := map[string]bool{}
	for _, m := range modules {
		for _, name := range messaging.ReplaySafeHandlerNames(m.handlers) {
			safe[name] = true
		}
	}
	var needPerson []string
	for _, name := range all {
		if !safe[name] {
			needPerson = append(needPerson, name)
		}
	}
	slices.Sort(needPerson)
	if len(needPerson) == 0 {
		t.Fatal("no handler waits for a person: the wiring was not read")
	}

	doc, err := os.ReadFile(deadLettersRunbook)
	if err != nil {
		t.Fatalf("%v (needed: a ### section for each of %v)", err, needPerson)
	}
	documented := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^### (\S+)\s*$`).FindAllStringSubmatch(string(doc), -1) {
		documented[m[1]] = true
	}
	for _, name := range needPerson {
		if !documented[name] {
			t.Errorf("%s: handler %q is not replay-safe and has no `### %s` remedy", deadLettersRunbook, name, name)
		}
	}
	known := map[string]bool{}
	for _, name := range all {
		known[name] = true
	}
	for name := range documented {
		if !known[name] {
			t.Errorf("%s: `### %s` names no handler the worker runs (remove or rename the section)", deadLettersRunbook, name)
		} else if safe[name] {
			t.Errorf("%s: `### %s` is replay-safe: its dead letters are replayed, so it needs no remedy section", deadLettersRunbook, name)
		}
	}
	if t.Failed() {
		t.Logf("handlers that wait for a person:\n  %s", strings.Join(needPerson, "\n  "))
	}
}

// Each saga the worker hosts reports its stall count (leadkart.saga.stalled), and the runbook's "Stuck sagas"
// names each.
func TestWorker_EverySagaReportsItsStall(t *testing.T) {
	t.Parallel()
	var sagas []string
	for _, m := range wiredModules(t) {
		for name := range m.stalls {
			sagas = append(sagas, name)
		}
	}
	slices.Sort(sagas)
	want := []string{"dispatch.consignment_note", "purchase.debit_note", "purchase.goods_receipt"}
	if !slices.Equal(sagas, want) {
		t.Fatalf("saga stall counters = %v, want %v", sagas, want)
	}
	doc, err := os.ReadFile(deadLettersRunbook)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range want {
		if !strings.Contains(string(doc), "`"+s+"`") {
			t.Errorf("%s: \"Stuck sagas\" does not name `%s`", deadLettersRunbook, s)
		}
	}
}
