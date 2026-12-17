package main

import (
	"fmt"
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

// replaySafeSection is the runbook's one section for every replay-safe handler that failed without timing
// out (review ops I-1): its dead letters are not replayable, so they wait for a person too.
const replaySafeSection = "## Replay-safe handlers that failed without timing out"

// remedyGaps lists what the runbook doc lacks for the handlers all (safe: the replay-safe ones): a
// "### <handler>" section with a "- **Check:**" line for each handler that is not replay-safe, no
// section for a ghost or a replay-safe handler, and the replay-safe section with a check query.
func remedyGaps(doc string, all []string, safe map[string]bool) []string {
	var gaps []string
	sections := map[string]string{}
	parts := regexp.MustCompile(`(?m)^#{2,3} `).Split(doc, -1)
	for _, p := range parts[1:] {
		title, body, _ := strings.Cut(p, "\n")
		sections[strings.TrimSpace(title)] = body
	}
	hasCheck := func(body string) bool { return regexp.MustCompile("(?m)^- \\*\\*Check:\\*\\* ").MatchString(body) }
	known := map[string]bool{}
	for _, name := range all {
		known[name] = true
		if safe[name] {
			continue
		}
		body, ok := sections[name]
		switch {
		case !ok:
			gaps = append(gaps, fmt.Sprintf("handler %q is not replay-safe and has no `### %s` remedy", name, name))
		case !hasCheck(body):
			gaps = append(gaps, fmt.Sprintf("`### %s` names no check (a `- **Check:**` line)", name))
		}
	}
	for _, m := range regexp.MustCompile(`(?m)^### (\S+)\s*$`).FindAllStringSubmatch(doc, -1) {
		switch name := m[1]; {
		case !known[name]:
			gaps = append(gaps, fmt.Sprintf("`### %s` names no handler the worker runs (remove or rename the section)", name))
		case safe[name]:
			gaps = append(gaps, fmt.Sprintf("`### %s` is replay-safe: it belongs in %q, not its own section", name, replaySafeSection))
		}
	}
	if body, ok := sections[strings.TrimPrefix(replaySafeSection, "## ")]; !ok || !hasCheck(body) || !strings.Contains(body, "SELECT") {
		gaps = append(gaps, fmt.Sprintf("no %q section with a check query (a replay-safe dead letter that did not time out is never replayed)", replaySafeSection))
	}
	return gaps
}

// Every handler the worker runs that is not marked replay-safe leaves its dead letters for a person
// (ADR 0071), so docs/runbooks/dead-letters.md carries a "### <handler name>" section for each with its
// check; a replay-safe handler that failed without timing out is covered by one shared section (review
// ops I-1). A section for a handler that no longer exists fails too, so the runbook never sends on-call
// after a ghost.
func TestWorker_EveryHandlerThatIsNotReplaySafeHasARemedy(t *testing.T) {
	t.Parallel()
	var all []string
	modules := wiredModules(t)
	safe := map[string]bool{}
	for _, m := range modules {
		for _, h := range m.handlers {
			all = append(all, h.HandlerName())
		}
		for _, name := range messaging.ReplaySafeHandlerNames(m.handlers) {
			safe[name] = true
		}
	}
	if len(all) == len(safe) {
		t.Fatal("no handler waits for a person: the wiring was not read")
	}
	doc, err := os.ReadFile(deadLettersRunbook)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range remedyGaps(string(doc), all, safe) {
		t.Errorf("%s: %s", deadLettersRunbook, g)
	}

	// the negative fixture: a runbook missing a section, a check and the replay-safe section, with a ghost
	fixture := "## Handlers that wait for a person\n\n### a.NeedsPerson\n\n- **Does:** x\n\n### a.Ghost\n\n- **Check:** `SELECT 1;`\n"
	gaps := remedyGaps(fixture, []string{"a.NeedsPerson", "a.Missing", "a.Safe"}, map[string]bool{"a.Safe": true})
	if len(gaps) != 4 {
		t.Fatalf("the gate over a broken runbook found %d gaps, want 4 (no check, missing, ghost, no replay-safe section): %v", len(gaps), gaps)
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
