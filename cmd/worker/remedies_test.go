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
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// deadLettersRunbook is the on-call page every dead letter that waits for a person points at.
const deadLettersRunbook = "../../docs/runbooks/dead-letters.md"

// wiredModules wires every module's worker side over a pool and a cache that never connect (construction
// touches neither): the handlers and saga counters the worker registers, read without a database.
func wiredModules(t *testing.T) []moduleWiring {
	t.Helper()
	modules, _ := wiredModulesOn(t, river.NewWorkers())
	return modules
}

// wiredModulesOn is [wiredModules] over the given river worker set, and returns the host dependencies it wired them over.
func wiredModulesOn(t *testing.T, workers *river.Workers) ([]moduleWiring, hostDeps) {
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
	deps := newHostDeps(pool, hc, log, time.Now)
	modules, _, err := wireModules(deps, workers, "test-signing-key-at-least-32-bytes-long")
	if err != nil {
		t.Fatal(err)
	}
	return modules, deps
}

// replaySafeSection is the runbook's one section for every replay-safe handler that failed without timing
// out (review ops I-1): its dead letters are not replayable, so they wait for a person too.
const replaySafeSection = "## Replay-safe handlers that failed without timing out"

// replayCommandLine is the command the replay-safe section gives on-call (round 3, N-1): the worker's own operator command.
const replayCommandLine = "go run ./cmd/worker replay-dead-letter"

// checkLine is a section's "- **Check:**" bullet with its continuation lines ("" when it has none).
var checkLine = regexp.MustCompile(`(?m)^- \*\*Check:\*\* .*(?:\n  .*)*`)

// runnableCheck is what a check must give on-call to run (round 2 item 8): a SQL SELECT (or WITH)
// in backticks ending in ";", or a named CLI command (`go run ./cmd/<name> ...`). Prose or a UI
// pointer is not a check.
var runnableCheck = regexp.MustCompile("`(?:(?:SELECT|WITH) [^`]+;|go run \\./cmd/[a-z-]+[^`]*)`")

// hasRunnableCheck reports whether body's check bullet names a query or a command to run.
func hasRunnableCheck(body string) bool { return runnableCheck.MatchString(checkLine.FindString(body)) }

// remedyGaps lists what the runbook doc lacks for the handlers all (safe: the replay-safe ones): a
// "### <handler>" section with a runnable "- **Check:**" line for each handler that is not replay-safe, no
// section for a ghost or a replay-safe handler, and the replay-safe section with a check query.
func remedyGaps(doc string, all []string, safe map[string]bool) []string {
	var gaps []string
	sections := map[string]string{}
	parts := regexp.MustCompile(`(?m)^#{2,3} `).Split(doc, -1)
	for _, p := range parts[1:] {
		title, body, _ := strings.Cut(p, "\n")
		sections[strings.TrimSpace(title)] = body
	}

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
		case checkLine.FindString(body) == "":
			gaps = append(gaps, fmt.Sprintf("`### %s` names no check (a `- **Check:**` line)", name))
		case !hasRunnableCheck(body):
			gaps = append(gaps, fmt.Sprintf("`### %s` names no runnable check (its `- **Check:**` line gives no SQL query ending in \";\" and no `go run ./cmd/...` command)", name))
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
	if body, ok := sections[strings.TrimPrefix(replaySafeSection, "## ")]; !ok || !hasRunnableCheck(body) {
		gaps = append(gaps, fmt.Sprintf("no %q section with a check query (a replay-safe dead letter that did not time out is never replayed)", replaySafeSection))
	} else if !strings.Contains(body, replayCommandLine) {
		gaps = append(gaps, fmt.Sprintf("%q names no replay command (`%s`): on-call has no way to deliver a replay-safe dead letter that did not time out", replaySafeSection, replayCommandLine))
	}
	if strings.Contains(doc, "engineer delivers") {
		gaps = append(gaps, "the runbook sends on-call to an engineer to deliver an event again: name the replay command instead")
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

	// the negative fixture: a runbook missing a section, a check, a runnable check and the replay-safe
	// section, with a ghost
	fixture := "## Handlers that wait for a person\n\n### a.NeedsPerson\n\n- **Does:** x\n\n### a.Prose\n\n- **Check:** look at the order in the app.\n\n### a.Ghost\n\n- **Check:** `go run ./cmd/worker list-dead-letters`\n"
	gaps := remedyGaps(fixture, []string{"a.NeedsPerson", "a.Prose", "a.Missing", "a.Safe"}, map[string]bool{"a.Safe": true})
	if len(gaps) != 5 {
		t.Fatalf("the gate over a broken runbook found %d gaps, want 5 (no check, a prose check, missing, ghost, no replay-safe section): %v", len(gaps), gaps)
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
	want := []string{"dispatch.consignment_note", "platform.lead_purchase", "purchase.debit_note", "purchase.goods_receipt"}
	for _, s := range ordersports.StalledStates { // a new way to stall fails here until it is counted
		want = append(want, "orders."+string(s.Cause))
	}
	slices.Sort(want)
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

// Round 3, N-1: the replay-safe section must name the replay command, and no section may hand the replay to an
// unnamed engineer.
func TestRemedyGaps_TheReplaySafeSectionNamesTheReplayCommand(t *testing.T) {
	t.Parallel()
	section := "## Replay-safe handlers that failed without timing out\n\n- **Check:** `go run ./cmd/worker list-dead-letters`\n"
	if gaps := remedyGaps(section, nil, nil); len(gaps) != 1 || !strings.Contains(gaps[0], "replay command") {
		t.Fatalf("a section without the command: %v, want one gap naming the replay command", gaps)
	}
	if gaps := remedyGaps(section+"- run `"+replayCommandLine+" -handler h -message-id m`\n", nil, nil); len(gaps) != 0 {
		t.Fatalf("a section with the command: %v, want none", gaps)
	}
	if gaps := remedyGaps(section+"`"+replayCommandLine+"` an engineer delivers the purchase again\n", nil, nil); len(gaps) != 1 {
		t.Fatalf("a section that sends on-call to an engineer: %v, want one gap", gaps)
	}
}

// Round 3, N-3: ADR 0071 must agree with the code on the consignment delivery: it is marked replay-safe, so it is
// named among the handlers delivered again, never among those that "stay for a person".
func TestADR0071_AgreesThatTheConsignmentDeliveryIsReplaySafe(t *testing.T) {
	t.Parallel()
	const delivered = "orders.subscribers.ConsignmentDelivered"
	safe := map[string]bool{}
	for _, m := range wiredModules(t) {
		for _, name := range messaging.ReplaySafeHandlerNames(m.handlers) {
			safe[name] = true
		}
	}
	if !safe[delivered] {
		t.Fatalf("%s is no longer replay-safe: this test and the ADR are stale", delivered)
	}
	doc, err := os.ReadFile("../../docs/adr/0071-data-is-retained-erasure-is-deferred.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(doc)
	if strings.Contains(text, "link and delivery steps") {
		t.Error("ADR 0071 still lists the consignment delivery step among the handlers that wait for a person")
	}
	if !strings.Contains(text, "the consignment delivery") {
		t.Error("ADR 0071 does not name the consignment delivery among the replay-safe handlers")
	}
}
